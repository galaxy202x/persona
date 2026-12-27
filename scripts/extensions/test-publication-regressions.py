#!/usr/bin/env python3
"""Regression cases for publication continuity, inventory and installable archives."""
import argparse
import copy
import importlib.util
import io
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import tarfile
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import index
import oci
from test_support import CatalogFixture, archive, isolated_environ

spec = importlib.util.spec_from_file_location("publisher_regressions", pathlib.Path(__file__).with_name("publish-oci.py"))
publisher = importlib.util.module_from_spec(spec)
spec.loader.exec_module(publisher)

oci_spec = importlib.util.spec_from_file_location("test_oci_regressions", pathlib.Path(__file__).with_name("test-oci.py"))
fake_oci = importlib.util.module_from_spec(oci_spec)
oci_spec.loader.exec_module(fake_oci)

sign_spec = importlib.util.spec_from_file_location("sign_index_regressions", pathlib.Path(__file__).with_name("sign-index.py"))
sign_index = importlib.util.module_from_spec(sign_spec)
sign_spec.loader.exec_module(sign_index)


def package(m, files=(), extra=()):
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w:gz") as archive:
        for name, data, mode in [("persona-extension.json", catalog.encode(m), 0o644), *files]:
            member = tarfile.TarInfo(m["id"] + "/" + name)
            member.size, member.mode = len(data), mode
            archive.addfile(member, io.BytesIO(data))
        for member, data in extra:
            archive.addfile(member, io.BytesIO(data))
    return output.getvalue()


class ArchiveRegressions(unittest.TestCase):
    def setUp(self):
        self.m = {"manifest_version": 1, "id": "demo", "version": "1.2.3", "name": "Demo"}

    def test_binary_must_be_executable(self):
        self.m["runtime"] = {"command": {"linux-amd64": "bin/demo"}}
        with self.assertRaisesRegex(ValueError, "executable"):
            publisher.check_archive(package(self.m, [("bin/demo", b"binary", 0o644)]), self.m)

    def test_referenced_files_must_exist(self):
        for contribution in ({"instructions": "assistant/style.md"}, {"skills": ["skills/demo"]},
                             {"gate": "assistant/gate.json"}):
            m = dict(self.m, contributes={"assistant": [dict(id="demo", **contribution)]})
            with self.subTest(contribution=contribution), self.assertRaisesRegex(ValueError, "missing"):
                publisher.check_archive(package(m), m)

    def test_path_and_nonordinary_files_are_rejected(self):
        for name, kind in (("demo/../escape", tarfile.REGTYPE), ("demo/link", tarfile.SYMTYPE),
                           ("demo/pipe", tarfile.FIFOTYPE), ("other/file", tarfile.REGTYPE)):
            member = tarfile.TarInfo(name)
            member.type, member.linkname = kind, "persona-extension.json"
            with self.subTest(name=name), self.assertRaises(ValueError):
                publisher.check_archive(package(self.m, extra=[(member, b"")]), self.m)

    def test_file_count_limit_includes_manifest(self):
        files = [("data/" + str(i), b"", 0o644) for i in range(20000)]
        with self.assertRaisesRegex(ValueError, "files"):
            publisher.check_archive(package(self.m, files), self.m)

    def test_oversized_regular_member_rejected_before_reading_body(self):
        member = tarfile.TarInfo("demo/large")
        member.size = 201 * 1024 * 1024
        # A tiny gzip with a huge declared member, not a large resource-consuming fixture.
        import gzip
        data = gzip.compress(tarfile.TarInfo("demo/").tobuf() + member.tobuf() + b"\0" * 10240)
        with self.assertRaises(ValueError):
            publisher.check_archive(data, self.m)

    def test_small_compressed_bomb_and_header_flood_are_bounded(self):
        import gzip
        # Use a small injected scan budget; production is bounded even for directories/PAX/padding.
        with mock.patch.object(publisher, "MAX_TAR_BYTES", 2048):
            with self.assertRaisesRegex(ValueError, "scan budget"):
                publisher.check_archive(gzip.compress(b"\0" * 10000), self.m)

    def test_manifest_limit_matches_hub_not_old_one_megabyte_limit(self):
        m = dict(self.m, description="x" * (256 * 1024))
        with self.assertRaisesRegex(ValueError, "manifest"):
            publisher.check_archive(package(m), m)

    def test_archive_scanner_never_uses_unbounded_getmembers(self):
        with mock.patch.object(tarfile.TarFile, "getmembers", side_effect=AssertionError("unbounded scan")):
            publisher.check_archive(package(self.m), self.m)

    def test_explicit_platform_does_not_require_other_runtime_binary(self):
        self.m["runtime"] = {"command": {"linux-amd64": "bin/linux", "darwin-arm64": "bin/mac"}}
        data = package(self.m, [("bin/linux", b"binary", 0o755)])
        publisher.check_archive(data, self.m, platform="linux-amd64")
        with self.assertRaisesRegex(ValueError, "binary"):
            publisher.check_archive(data, self.m, platform="any")
        with self.assertRaisesRegex(ValueError, "platform"):
            publisher.check_archive(data, self.m, platform="windows-amd64")

    def test_gate_reference_does_not_require_a_json_filename_suffix(self):
        self.m["contributes"] = {"assistant": [{"id": "demo", "skills": ["skills/demo"], "gate": "assistant/gate"}]}
        files = [("skills/demo/SKILL.md", b"skill", 0o644), ("skills/demo/run.py", b"script", 0o644),
                 ("assistant/gate", catalog.encode({"command": "demo", "title": "Demo", "script": "demo/run.py"}), 0o644)]
        publisher.check_archive(package(self.m, files), self.m)

    def test_gate_script_must_be_a_safe_existing_skill_file(self):
        self.m["contributes"] = {"assistant": [{"id": "demo", "skills": ["skills/demo"], "gate": "assistant/gate.json"}]}
        files = [("skills/demo/SKILL.md", b"skill", 0o644),
                 ("assistant/gate.json", catalog.encode({"command": "demo", "title": "Demo", "script": "demo/missing.py"}), 0o644)]
        with self.assertRaisesRegex(ValueError, "missing"):
            publisher.check_archive(package(self.m, files), self.m)
        files.append(("skills/demo/missing.py", b"script", 0o644))
        publisher.check_archive(package(self.m, files), self.m)
    def test_source_runtime_requires_matching_bundle_digest(self):
        self.m["runtime"] = {"mode": "deno", "source": {"entry": "src/index.ts", "bundle": "build/main.mjs", "sha256": "0" * 64}}
        data = package(self.m, [("build/main.mjs", b"export default {};\n", 0o644)])
        with self.assertRaisesRegex(ValueError, "digest"):
            publisher.check_archive(data, self.m)
        import hashlib
        self.m["runtime"]["source"]["sha256"] = hashlib.sha256(b"export default {};\n").hexdigest()
        data = package(self.m, [("build/main.mjs", b"export default {};\n", 0o644)])
        publisher.check_archive(data, self.m)
        changed = package(self.m, [("build/main.mjs", b"different", 0o644)])
        with self.assertRaisesRegex(ValueError, "digest"):
            publisher.check_archive(changed, self.m)
        with self.assertRaisesRegex(ValueError, "runtime"):
            publisher.check_archive(package(self.m, [("build/main.mjs", b"different", 0o644)]), self.m)


class InventoryRegressions(CatalogFixture, unittest.TestCase):
    def test_tags_only_change_reuses_original_package(self):
        self.entry["packages"][0]["url"] = "oci:ghcr.io/" + oci.repository("demo") + "@sha256:" + "1" * 64
        with mock.patch.object(publisher.manifests, "ids", return_value=["demo"]), \
             mock.patch.object(publisher.manifests, "packaged", return_value=self.entry["manifest"]), \
             mock.patch.object(publisher.manifests, "tags", return_value=["new"]):
            result = publisher.desired_entries(self.body, "versions")
        self.assertEqual(result, [dict(self.entry, tags=["new"])])

    def test_deleted_inventory_id_is_removed_without_registry_history_writes(self):
        self.entry["packages"][0]["url"] = "oci:ghcr.io/" + oci.repository("demo") + "@sha256:" + "1" * 64
        raw, _ = self.write_signed(self.body)
        plan = {"repository_id": publisher.SOURCE_REPOSITORY_ID, "head_sha": "1" * 40, "mode": "versions",
                "base_payload_sha256": oci.digest(raw), "entries": [], "release_receipts": [],
                "removed_ids": ["demo"], "catalog_update_required": True}
        with mock.patch.object(publisher.manifests, "ids", return_value=[]):
            factory = mock.Mock()
            result = catalog.loads(publisher.generate_payload(plan, self.catalog_path, "1" * 40, factory))
        self.assertEqual(result["extensions"], [])
        factory.assert_not_called()

    def test_deletion_push_emits_explicit_catalog_update_without_package_upload(self):
        import argparse
        self.entry["packages"][0]["url"] = "oci:ghcr.io/" + oci.repository("demo") + "@sha256:" + "1" * 64
        self.write_signed(self.body)
        output = self.directory / "plan"
        args = argparse.Namespace(catalog=self.catalog_path, mode="versions", output=output, head_sha="1" * 40)
        with mock.patch.object(publisher, "cutover_gate"), mock.patch.object(publisher.manifests, "ids", return_value=[]), \
             mock.patch.object(publisher.oci, "Registry") as registry, \
             mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic", GITHUB_ACTOR="fixture"), clear=True):
            publisher.push(args)
        registry.assert_not_called()
        plan = catalog.loads((output / "plan.json").read_bytes())
        self.assertEqual(plan["removed_ids"], ["demo"])
        self.assertIs(plan["catalog_update_required"], True)
        self.assertEqual(plan["entries"], [])
        with mock.patch.object(publisher.manifests, "ids", return_value=[]):
            factory = mock.Mock()
            plan["removed_ids"] = []
            with self.assertRaisesRegex(ValueError, "deletion"):
                publisher.generate_payload(plan, self.catalog_path, "1" * 40, factory)
            factory.assert_not_called()

    def test_changed_payload_requires_signed_base_provenance(self):
        base = self.directory / "base.json"
        base.write_bytes(self.catalog_path.read_bytes())
        self.entry["manifest"]["version"] = "2.0.0"
        self.write_signed(self.body)
        self.assertFalse(index.check(self.catalog_path, base_catalog=base, repository_id=publisher.SOURCE_REPOSITORY_ID))

    def test_same_raw_payload_signature_conversion_is_allowed(self):
        base = self.directory / "base.json"
        base.write_bytes(self.payload_path.read_bytes())
        sig = catalog.loads(self.catalog_path.read_bytes())["signatures"][0]
        self.assertTrue(index.check(self.catalog_path, base_catalog=base, base_signature=sig,
                                    repository_id=publisher.SOURCE_REPOSITORY_ID))

    def test_signed_continuation_cannot_replay_after_another_merge(self):
        base = self.directory / "base.json"
        base.write_bytes(self.catalog_path.read_bytes())
        raw = catalog.verified(base)[0]
        self.body["generation"] = {"repository": publisher.SOURCE_REPOSITORY, "repository_id": publisher.SOURCE_REPOSITORY_ID,
                                   "base_catalog_hash": oci.digest(raw), "source_commit": "1" * 40,
                                   "source_inventory_hash": "sha256:" + "2" * 64, "mode": "versions"}
        self.entry["manifest"]["version"] = "2.0.0"
        self.write_signed(self.body)
        with mock.patch.object(index, "check_source", return_value=None):
            self.assertTrue(index.check(self.catalog_path, base_catalog=base, repository_id=publisher.SOURCE_REPOSITORY_ID,
                                        base_ref="3" * 40))
            stale = self.catalog_path.read_bytes()
            base.write_bytes(stale)
            self.entry["manifest"]["version"] = "3.0.0"
            self.body["generation"]["base_catalog_hash"] = oci.digest(catalog.verified(base)[0])
            self.write_signed(self.body)
            base.write_bytes(self.catalog_path.read_bytes())
            self.catalog_path.write_bytes(stale)
            self.assertFalse(index.check(self.catalog_path, base_catalog=base, repository_id=publisher.SOURCE_REPOSITORY_ID,
                                         base_ref="3" * 40))


class GitContinuityRegressions(CatalogFixture, unittest.TestCase):
    def setUp(self):
        super().setUp()
        self.repo = self.directory / "repo"
        self.repo.mkdir()
        self.run_git("init", "-q")
        patch = mock.patch.object(index, "ROOT", str(self.repo))
        patch.start()
        self.addCleanup(patch.stop)
        self.source_path = self.repo / "extensions/demo/persona-extension.json"
        self.source_path.parent.mkdir(parents=True)
        self.source_path.write_bytes(catalog.encode(dict(self.entry["manifest"], tags=self.entry["tags"])))
        (self.repo / "persona-extensions.json").write_bytes(self.catalog_path.read_bytes())
        self.original = self.commit("Initial synthetic catalog")
        self.pr_base = self.original

    def run_git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), *args], check=True, capture_output=True, timeout=30).stdout

    def commit(self, message):
        self.run_git("add", ".")
        self.run_git("-c", "user.name=Fixture", "-c", "user.email=me@example.com", "commit", "-qm", message)
        return self.run_git("rev-parse", "HEAD").decode().strip()

    def candidate(self):
        self.body["extensions"][0]["manifest"]["version"] = "2.0.0"
        self.sign_candidate()

    def sign_candidate(self):
        base_raw = index.tree_catalog(self.pr_base)[0]
        self.body["generation"] = {"repository": catalog.SOURCE_REPOSITORY, "repository_id": catalog.SOURCE_REPOSITORY_ID,
                                   "base_catalog_hash": catalog.payload_hash(base_raw), "source_commit": self.pr_base,
                                   "source_inventory_hash": catalog.inventory_hash(index.tree_inventory(self.pr_base)), "mode": "versions"}
        self.write_signed(self.body)

    def advance_source(self):
        self.source_path.write_bytes(catalog.encode(dict(self.entry["manifest"], version="2.0.0", tags=self.entry["tags"])))
        self.pr_base = self.commit("Advance source version")

    def check(self, **changes):
        return index.check(self.catalog_path, base_ref=changes.get("base_ref", self.pr_base),
                           repository_id=changes.get("repository_id", catalog.SOURCE_REPOSITORY_ID))

    def test_real_pr_base_and_current_signed_catalog_pass(self):
        self.advance_source()
        self.candidate()
        self.assertTrue(self.check())
        example = os.environ.get("PERSONA_SYNTHETIC_PROVENANCE_EXAMPLE")
        if example:
            with open(example, "xb") as output:
                output.write(self.catalog_path.read_bytes())

    def compatibility_candidate(self):
        self.entry["manifest"]["configuration"] = {"type": "object", "properties": {
            "first": {"type": "string"}, "second": {"type": "boolean"},
        }}
        self.entry["l10n"] = {"en": {"name": "Compatible demo"}}
        self.write_signed(self.body)
        (self.repo / "persona-extensions.json").write_bytes(self.catalog_path.read_bytes())
        current = dict(self.entry["manifest"], version="2.0.0", engines={"persona": ">=202611250000"})
        self.source_path.write_bytes(catalog.encode(dict(current, tags=self.entry["tags"])))
        self.pr_base = self.commit("Require a newer synthetic hub")
        release = {"manifest": current, "packages": [dict(self.entry["packages"][0], sha256="2" * 64)]}
        self.entry["releases"] = [release]
        self.sign_candidate()

    def test_compatibility_release_is_exactly_the_signed_base(self):
        self.compatibility_candidate()
        self.assertTrue(self.check())
        for path, value in (
            (("packages", 0, "sha256"), "3" * 64),
            (("packages", 0, "url"), "https://example.com/replaced.tar.gz"),
            (("manifest", "name"), "Fabricated baseline"),
            (("manifest", "manifest_version"), True),
            (("manifest", "configuration", "properties"), {"second": {"type": "boolean"}, "first": {"type": "string"}}),
            (("l10n", "en", "name"), "Fabricated translation"),
        ):
            with self.subTest(path=path):
                original = self.body["extensions"]
                self.body["extensions"] = copy.deepcopy(original)
                node = self.body["extensions"][0]
                for part in path[:-1]:
                    node = node[part]
                node[path[-1]] = value
                self.sign_candidate()  # A fresh valid signature cannot change the compatibility fields.
                self.assertFalse(self.check())
                self.body["extensions"] = original
        self.entry.pop("l10n")
        self.sign_candidate()
        self.assertFalse(self.check())

    def test_existing_baseline_cannot_be_replaced_by_a_previously_signed_alternative(self):
        self.compatibility_candidate()
        (self.repo / "persona-extensions.json").write_bytes(self.catalog_path.read_bytes())
        previous = self.entry["releases"][0]
        current = dict(previous["manifest"], version="3.0.0", engines={"persona": ">=202611260000"})
        self.source_path.write_bytes(catalog.encode(dict(current, tags=self.entry["tags"])))
        self.pr_base = self.commit("Advance the alternative release")
        self.entry["releases"] = [dict(previous, manifest=current)]
        self.sign_candidate()
        self.assertTrue(self.check())

        self.entry.pop("l10n")
        self.entry.update(previous)
        self.sign_candidate()
        self.assertFalse(self.check())

    def test_current_release_must_match_trusted_source(self):
        self.compatibility_candidate()
        self.entry["releases"][0]["manifest"]["description"] = "Not in the source tree"
        self.sign_candidate()
        self.assertFalse(self.check())

    def test_required_compatibility_release_cannot_be_dropped(self):
        self.compatibility_candidate()
        self.entry.update(self.entry.pop("releases")[0])
        self.sign_candidate()
        self.assertFalse(self.check())

    def test_bootstrap_mode_cannot_skip_compatibility_provenance(self):
        self.compatibility_candidate()
        self.body["generation"]["mode"] = "bootstrap"
        self.write_signed(self.body)
        self.assertFalse(self.check())
        self.entry.update(self.entry.pop("releases")[0])
        self.write_signed(self.body)
        self.assertFalse(self.check())

    def test_old_valid_signed_artifact_fails_against_new_real_base(self):
        self.advance_source()
        self.candidate()
        stale = self.catalog_path.read_bytes()
        (self.repo / "persona-extensions.json").write_bytes(stale)
        self.pr_base = self.commit("Merge newer catalog")
        self.body["extensions"][0]["tags"] = ["new"]
        self.source_path.write_bytes(catalog.encode(dict(self.entry["manifest"], tags=["new"])))
        self.pr_base = self.commit("Advance source tags")
        self.body["generation"]["base_catalog_hash"] = catalog.payload_hash(index.tree_catalog(self.pr_base)[0])
        self.body["generation"]["source_commit"] = self.pr_base
        self.body["generation"]["source_inventory_hash"] = catalog.inventory_hash(index.tree_inventory(self.pr_base))
        self.write_signed(self.body)
        self.assertTrue(self.check())
        (self.repo / "persona-extensions.json").write_bytes(self.catalog_path.read_bytes())
        self.pr_base = self.commit("Merge current catalog")
        self.catalog_path.write_bytes(stale)
        self.assertFalse(self.check())

    def test_docs_only_base_advance_keeps_valid_signed_continuation(self):
        self.advance_source()
        self.candidate()
        (self.repo / "NOTES.txt").write_text("Synthetic documentation change\n")
        self.pr_base = self.commit("Advance documentation only")
        self.assertTrue(self.check())

    def auto_patch_candidate(self, changed_files):
        # The published catalog is 1.2.3 and anchors change detection at the initial commit.
        prior_body = copy.deepcopy(self.body)
        prior_body["generation"] = {
            "repository": catalog.SOURCE_REPOSITORY, "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": catalog.payload_hash(catalog.encode(prior_body)),
            "source_commit": self.original,
            "source_inventory_hash": catalog.inventory_hash(index.tree_inventory(self.original)),
            "mode": "versions"}
        prior_path = self.directory / "published-1.2.3.json"
        prior_payload, _ = self.write_signed(prior_body)
        prior_path.write_bytes(self.catalog_path.read_bytes())
        for relative, content in changed_files:
            path = self.repo / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content)
        new_sha = self.commit("Change extension source without bumping version")
        # The tracked manifest still says 1.2.3; the signed catalog carries the deterministic patch 1.2.4.
        candidate = copy.deepcopy(self.body)
        candidate["extensions"][0]["manifest"]["version"] = "1.2.4"
        candidate["generation"] = {
            "repository": catalog.SOURCE_REPOSITORY, "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": catalog.payload_hash(prior_payload),
            "source_commit": new_sha,
            "source_inventory_hash": catalog.inventory_hash(index.tree_inventory(new_sha)),
            "mode": "versions"}
        self.write_signed(candidate)
        return prior_path, new_sha

    def test_code_only_change_requires_and_accepts_auto_patch(self):
        prior_path, new_sha = self.auto_patch_candidate([
            ("extensions/demo/src/change.py", "value = 1\n"),
        ])
        self.assertTrue(index.check(self.catalog_path, base_catalog=prior_path, base_ref=new_sha,
                                   repository_id=catalog.SOURCE_REPOSITORY_ID))

    def test_production_spec_package_is_publishable_but_spec_test_modules_are_not(self):
        # Bare `spec` directories hold production Go packages (e.g. whatsapp/internal/wa/spec); only
        # the *.spec.ts/js/... file suffixes are test-only.
        production = self.repo / "extensions/whatsapp/internal/wa/spec"
        production.mkdir(parents=True)
        (production / "spec.go").write_text("package spec\n")
        (self.repo / "extensions/telegram/internal/tg/spec").mkdir(parents=True)
        (self.repo / "extensions/telegram/internal/tg/spec/client.go").write_text("package spec\n")
        tests = self.repo / "extensions/demo"
        (tests / "foo.spec.ts").write_text("describe('x', () => {})\n")
        (tests / "foo.test.js").write_text("test('x', () => {})\n")
        (tests / "tests").mkdir(exist_ok=True)
        (tests / "tests" / "spec_helpers.py").write_text("def test_ok():\n    pass\n")
        new_sha = self.commit("Add production spec packages alongside spec test modules")
        changed = index.publishable_changed_ids(self.original, new_sha)
        self.assertEqual(changed, {"whatsapp", "telegram"})

    def test_test_only_change_does_not_require_a_new_release(self):
        prior_path, new_sha = self.auto_patch_candidate([
            ("extensions/demo/tests/test_change.py", "def test_ok():\n    assert True\n"),
        ])
        # The candidate still carries 1.2.4 in this helper; a test-only change must resolve to no release,
        # so the mismatching patch is rejected. The unchanged 1.2.3 catalog is accepted instead.
        self.assertFalse(index.check(self.catalog_path, base_catalog=prior_path, base_ref=new_sha,
                                    repository_id=catalog.SOURCE_REPOSITORY_ID))
        unchanged = copy.deepcopy(self.body)
        unchanged["generation"] = {
            "repository": catalog.SOURCE_REPOSITORY, "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": catalog.payload_hash(catalog.verified(prior_path)[0]),
            "source_commit": new_sha,
            "source_inventory_hash": catalog.inventory_hash(index.tree_inventory(new_sha)),
            "mode": "versions"}
        self.write_signed(unchanged)
        self.assertTrue(index.check(self.catalog_path, base_catalog=prior_path, base_ref=new_sha,
                                    repository_id=catalog.SOURCE_REPOSITORY_ID))

    def test_signed_source_inventory_cannot_be_replayed_after_source_removal(self):
        self.advance_source()
        self.candidate()
        self.source_path.unlink()
        self.pr_base = self.commit("Remove source extension")
        self.assertFalse(self.check())

    def test_foreign_repo_nonancestor_or_forged_inventory_fails(self):
        self.advance_source()
        self.candidate()
        self.assertFalse(self.check(repository_id=123))
        self.body["generation"]["source_commit"] = "0" * 40
        self.write_signed(self.body)
        self.assertFalse(self.check())
        self.body["generation"]["source_commit"] = self.pr_base
        self.body["generation"]["source_inventory_hash"] = "sha256:" + "0" * 64
        self.write_signed(self.body)
        self.assertFalse(self.check())

    def test_rename_declaration_must_match_real_signed_source_inventory(self):
        source = dict(self.entry['manifest'], id='renamed', version='2.0.0',
                      tags=self.entry['tags'], replaces='demo')
        target = self.repo / 'extensions/renamed/persona-extension.json'
        target.parent.mkdir(parents=True)
        target.write_bytes(catalog.encode(source))
        self.source_path.unlink()
        self.pr_base = self.commit('Declare a synthetic replacement')
        self.body['extensions'] = [dict(self.entry, manifest={k: v for k, v in source.items()
                                                            if k not in ('tags', 'replaces')},
                                       replaces='demo')]
        self.body['generation'] = {
            'repository': catalog.SOURCE_REPOSITORY, 'repository_id': catalog.SOURCE_REPOSITORY_ID,
            'base_catalog_hash': catalog.payload_hash(index.tree_catalog(self.pr_base)[0]),
            'source_commit': self.pr_base,
            'source_inventory_hash': catalog.inventory_hash(index.tree_inventory(self.pr_base)),
            'mode': 'versions'}
        self.write_signed(self.body)
        self.assertTrue(self.check())
        for predecessor in ('unrelated', None):
            with self.subTest(predecessor=predecessor):
                if predecessor is None:
                    self.body['extensions'][0].pop('replaces')
                else:
                    self.body['extensions'][0]['replaces'] = predecessor
                # A valid fresh signature cannot override reviewed source ownership.
                self.write_signed(self.body)
                self.assertFalse(self.check())

    def test_initial_conversion_against_real_raw_base_tree(self):
        raw, _ = self.write_signed(self.body)
        signature = catalog.loads(self.catalog_path.read_bytes())["signatures"][0]
        (self.repo / "persona-extensions.json").write_bytes(raw)
        (self.repo / "persona-extensions.json.sig").write_bytes(catalog.encode(signature))
        self.pr_base = self.commit("Synthetic detached catalog")
        self.assertTrue(self.check())
        self.entry["manifest"]["version"] = "9.0.0"
        self.write_signed(self.body)
        self.assertFalse(self.check())


class DeferredFailureContinuityRegressions(CatalogFixture, unittest.TestCase):
    """Plan -> validate-run -> payload -> sign -> check_source across a failing plugin's retries."""

    def setUp(self):
        super().setUp()
        self.repo = self.directory / "repo"
        self.repo.mkdir()
        self.git("init", "-q")
        self.start_patch(mock.patch.object(index, "ROOT", str(self.repo)))
        self.start_patch(mock.patch.object(publisher.manifests, "ROOT", str(self.repo)))
        # package.sh is a stub; its dist output lives under the patched catalog root.
        self.dist = self.directory / "dist"
        self.dist.mkdir()
        self.start_patch(mock.patch.object(publisher.catalog, "ROOT", self.directory))
        self.server = fake_oci.FakeRegistry()
        self.source = {
            "demo": {"manifest_version": 1, "id": "demo", "version": "1.0.0", "name": "Demo"},
            "other": {"manifest_version": 1, "id": "other", "version": "2.0.0", "name": "Other"},
        }
        for extension_id, manifest in self.source.items():
            path = self.repo / "extensions" / extension_id / "persona-extension.json"
            path.parent.mkdir(parents=True)
            path.write_bytes(catalog.encode(manifest))
        self.initial_sha = self.commit("Initial two-extension source")
        self.old_descriptors = {}
        for extension_id, manifest in self.source.items():
            self.old_descriptors[extension_id] = self.register(manifest)
        self.body["extensions"] = [
            {"manifest": dict(manifest), "tags": [], "packages": [self.old_descriptors[extension_id]]}
            for extension_id, manifest in self.source.items()
        ]
        self.body["generation"] = {
            "repository": catalog.SOURCE_REPOSITORY,
            "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": "sha256:" + "0" * 64,
            "source_commit": self.initial_sha,
            "source_inventory_hash": catalog.inventory_hash(index.tree_inventory(self.initial_sha)),
            "mode": "versions",
        }
        self.initial_payload, _ = self.write_signed(self.body)
        self.initial_catalog = self.directory / "catalog-0.json"
        self.initial_catalog.write_bytes(self.catalog_path.read_bytes())
        self.catalog_path = self.initial_catalog
        self.next_version = {"demo": "1.0.1", "other": "2.0.1"}

    def start_patch(self, patch):
        patch.start()
        self.addCleanup(patch.stop)

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), *args], check=True,
                              capture_output=True, timeout=30).stdout

    def commit(self, message):
        self.git("add", ".")
        self.git("-c", "user.name=Fixture", "-c", "user.email=me@example.com",
                 "commit", "-qm", message)
        return self.git("rev-parse", "HEAD").decode().strip()

    def register(self, manifest):
        data = archive(manifest)
        encoded = oci.manifest_bytes(oci.manifest(
            manifest["id"], manifest["version"], oci.digest(data), len(data)))
        ref = oci.digest(encoded)
        self.server.blobs.update({oci.digest(data): data, oci.digest(oci.EMPTY_CONFIG): oci.EMPTY_CONFIG})
        self.server.manifests.update({manifest["version"]: encoded, ref: encoded})
        return {"url": oci.package_url(manifest["id"], ref),
                "sha256": oci.digest(data)[7:], "size": len(data)}

    def add_source_change(self, extension_id, marker):
        path = self.repo / "extensions" / extension_id / "src" / "change.py"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(marker)
        return self.commit("Change " + extension_id)

    def run_args(self, output, catalog, head_sha, run_id):
        return argparse.Namespace(
            repository=publisher.SOURCE_REPOSITORY,
            repository_id=publisher.SOURCE_REPOSITORY_ID,
            ref="refs/heads/main", head_sha=head_sha, confirm_cutover=True, run_id=run_id,
            mode="versions", output=str(output), catalog=str(catalog),
            distribution_repository=publisher.DISTRIBUTION_REPOSITORY)

    def push_run(self, run_number, catalog_path, head_sha, fail_id=None):
        output = self.directory / f"push-{run_number}"
        args = self.run_args(output, catalog_path, head_sha, str(100 + run_number))
        env = isolated_environ(GHCR_TOKEN="synthetic-token", GITHUB_ACTOR="synthetic-user")
        real_run = publisher.subprocess.run
        built = []

        def fake_run(cmd, *cmd_args, **kwargs):
            if cmd and str(cmd[0]).endswith("package.sh"):
                extension_id = cmd[1]
                built.append(extension_id)
                if extension_id == fail_id:
                    raise subprocess.CalledProcessError(1, cmd)
                version = kwargs.get("env", {}).get("PERSONA_PACKAGE_VERSION",
                                                    self.next_version[extension_id])
                manifest = dict(self.source[extension_id], version=version)
                (self.dist / oci.filename(extension_id, version)).write_bytes(archive(manifest))
                return mock.Mock(returncode=0)
            return real_run(cmd, *cmd_args, **kwargs)

        real_registry = oci.Registry
        with mock.patch.object(publisher, "cutover_gate"), \
                mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                mock.patch.object(publisher.catalog_l10n, "catalog_diff_ids", return_value=[]), \
                mock.patch.object(publisher.subprocess, "run", side_effect=fake_run), \
                mock.patch.object(publisher.oci, "Registry",
                                  side_effect=lambda path, token, username:
                                  real_registry(path, token, username, transport=self.server)), \
                mock.patch.dict(os.environ, env, clear=True):
            publisher.push(args)
        plan = catalog.loads((output / "plan.json").read_bytes())
        return plan, args, built

    def validate_run(self, args, head_sha):
        run = {"repository": {"id": publisher.SOURCE_REPOSITORY_ID}, "head_sha": head_sha,
               "head_branch": "main", "path": publisher.PUBLISH_WORKFLOW, "event": "push"}
        jobs = {"total_count": 1, "jobs": [{
            "name": publisher.PACKAGES_JOB_NAME, "status": "completed", "conclusion": "success"}]}
        with mock.patch.object(publisher, "cutover_gate"), \
                mock.patch.object(publisher, "gh",
                                  side_effect=[catalog.encode(run), catalog.encode(jobs)]):
            publisher.validate_run(args)

    def generate_and_sign(self, run_number, plan, catalog_path, head_sha):
        factory = lambda path: oci.Registry(path, transport=self.server)
        with mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                mock.patch.object(publisher.catalog_l10n, "catalog_diff_ids", return_value=[]):
            payload = publisher.generate_payload(plan, catalog_path, head_sha, factory)
        payload_path = self.directory / f"payload-{run_number}.json"
        payload_path.write_bytes(payload)
        signed_path = self.directory / f"signed-{run_number}.json"
        with mock.patch.dict(os.environ,
                             isolated_environ(EXTENSION_MARKET_SIGNING_KEY=self.key.read_text()),
                             clear=True):
            sign_index.sign(payload_path, signed_path, source_commit=head_sha,
                            base_catalog=catalog_path)
        self.assertTrue(index.check(signed_path, base_catalog=catalog_path, base_ref=head_sha,
                                    repository_id=catalog.SOURCE_REPOSITORY_ID))
        return payload, signed_path

    def test_failed_plugin_keeps_earliest_baseline_and_clears_after_success(self):
        # Run 1: both extensions changed; the healthy demo publishes, other fails at package.
        head_1 = self.add_source_change("demo", "demo = 1\n")
        head_1 = self.add_source_change("other", "other = 1\n")
        plan1, args1, built1 = self.push_run(1, self.initial_catalog, head_1, fail_id="other")
        self.assertEqual([e["manifest"]["id"] for e in plan1["entries"]], ["demo"])
        self.assertEqual(built1, ["demo", "other"])
        self.assertEqual([f["id"] for f in plan1["failed_extensions"]], ["other"])
        self.validate_run(args1, head_1)
        payload1, signed1 = self.generate_and_sign(
            1, plan1, self.initial_catalog, head_1)
        body1 = catalog.loads(payload1)
        self.assertEqual(
            body1["generation"]["deferred_extensions"], {"other": self.initial_sha})
        versions1 = {e["manifest"]["id"]: e["manifest"]["version"] for e in body1["extensions"]}
        self.assertEqual(versions1, {"demo": "1.0.1", "other": "2.0.0"})

        # Run 2: another plugin (demo) changes and other fails again; no window is lost and the
        # baseline stays the earliest observed failure commit, not head_1/head_2.
        head_2 = self.add_source_change("demo", "demo = 2\n")
        plan2, args2, built2 = self.push_run(2, signed1, head_2, fail_id="other")
        self.assertEqual([e["manifest"]["id"] for e in plan2["entries"]], ["demo"])
        self.assertEqual(built2, ["demo", "other"])
        self.validate_run(args2, head_2)
        payload2, signed2 = self.generate_and_sign(2, plan2, signed1, head_2)
        body2 = catalog.loads(payload2)
        self.assertEqual(
            body2["generation"]["deferred_extensions"], {"other": self.initial_sha})
        versions2 = {e["manifest"]["id"]: e["manifest"]["version"] for e in body2["extensions"]}
        self.assertEqual(versions2, {"demo": "1.0.2", "other": "2.0.0"})

        # Run 3: no new code for other beyond its baseline change; a retry at the same lineage publishes
        # it, and the healthy demo is not re-resolved. The deferred map is omitted when nothing fails.
        head_3 = self.add_source_change("other", "other = 2\n")
        plan3, args3, built3 = self.push_run(3, signed2, head_3)
        self.assertEqual([e["manifest"]["id"] for e in plan3["entries"]], ["other"])
        self.assertEqual(built3, ["other"])
        self.assertEqual(plan3["failed_extensions"], [])
        self.validate_run(args3, head_3)
        payload3, signed3 = self.generate_and_sign(3, plan3, signed2, head_3)
        body3 = catalog.loads(payload3)
        self.assertNotIn("deferred_extensions", body3["generation"])
        versions3 = {e["manifest"]["id"]: e["manifest"]["version"] for e in body3["extensions"]}
        self.assertEqual(versions3, {"demo": "1.0.2", "other": "2.0.1"})

    def test_deferred_first_release_stays_absent_until_it_publishes(self):
        # A brand-new extension that fails its first package has no prior catalog entry: the initial
        # marker "" is valid and check_source keeps it out of the signed inventory.
        head = self.add_source_change("demo", "demo = 1\n")
        fresh = {"manifest_version": 1, "id": "fresh", "version": "0.1.0", "name": "Fresh"}
        fresh_path = self.repo / "extensions" / "fresh" / "persona-extension.json"
        fresh_path.parent.mkdir(parents=True)
        fresh_path.write_bytes(catalog.encode(fresh))
        head = self.commit("Add fresh extension")
        self.source["fresh"] = fresh
        plan, args, built = self.push_run(1, self.initial_catalog, head, fail_id="fresh")
        self.assertEqual([e["manifest"]["id"] for e in plan["entries"]], ["demo"])
        self.assertEqual(built, ["demo", "fresh"])
        self.assertEqual([(f["id"], f["stage"]) for f in plan["failed_extensions"]],
                         [("fresh", "package")])
        self.validate_run(args, head)
        payload, signed = self.generate_and_sign(1, plan, self.initial_catalog, head)
        body = catalog.loads(payload)
        self.assertEqual(body["generation"]["deferred_extensions"], {"fresh": ""})
        self.assertNotIn("fresh", {e["manifest"]["id"] for e in body["extensions"]})

    def add_fresh(self):
        fresh = {"manifest_version": 1, "id": "fresh", "version": "0.1.0", "name": "Fresh"}
        path = self.repo / "extensions" / "fresh" / "persona-extension.json"
        path.parent.mkdir(parents=True)
        path.write_bytes(catalog.encode(fresh))
        self.source["fresh"], self.next_version["fresh"] = fresh, fresh["version"]
        return self.commit("Add fresh extension")

    def catalog_run(self, run_number, plan, catalog_path, head_sha, private=(), error=None):
        """Run the whole anonymous phase offline; `private` ids answer 404 on their package page."""
        plan_path = self.directory / f"push-{run_number}" / "plan.json"
        output = self.directory / f"unsigned-{run_number}"
        args = self.run_args(output, catalog_path, head_sha, str(100 + run_number))
        args.plan, args.refresh_metadata = str(plan_path), False
        self.pages_read = []

        def read(extension_id, pacer=None):
            self.pages_read.append(extension_id)
            if extension_id in private:
                raise error or publisher.downloads.NotPublic("synthetic 404 for " + extension_id)
            return 7

        real_snapshot = publisher.downloads.snapshot
        with mock.patch.object(publisher, "cutover_gate"), \
                mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                mock.patch.object(publisher.catalog_l10n, "check_present"), \
                mock.patch.object(publisher.catalog_l10n, "check_tag_coverage"), \
                mock.patch.object(publisher.downloads, "snapshot",
                                  side_effect=lambda ids, **kwargs: real_snapshot(ids, reader=read, **kwargs)):
            publisher.catalog_phase(args, lambda path: oci.Registry(path, transport=self.server))
        return catalog.loads(plan_path.read_bytes()), output

    def report(self, run_number):
        summary = self.directory / f"summary-{run_number}.md"
        with mock.patch.dict(os.environ, {"GITHUB_STEP_SUMMARY": str(summary)}):
            status = publisher.report_failures(self.directory / f"push-{run_number}" / "plan.json", fail=True)
        return status, summary.read_text()

    def sign_output(self, run_number, output, catalog_path, head_sha):
        signed = self.directory / f"signed-{run_number}.json"
        with mock.patch.dict(os.environ,
                             isolated_environ(EXTENSION_MARKET_SIGNING_KEY=self.key.read_text()), clear=True):
            sign_index.sign(output / "payload.json", signed, source_commit=head_sha, base_catalog=catalog_path)
        self.assertTrue(index.check(signed, base_catalog=catalog_path, base_ref=head_sha,
                                    repository_id=catalog.SOURCE_REPOSITORY_ID))
        return signed

    def test_private_first_release_is_skipped_alone_and_listed_once_public(self):
        self.add_source_change("demo", "demo = 1\n")
        head = self.add_fresh()
        plan, _, _ = self.push_run(1, self.initial_catalog, head)
        self.assertEqual([e["manifest"]["id"] for e in plan["entries"]], ["demo", "fresh"])
        self.assertEqual(plan["failed_extensions"], [])

        plan, output = self.catalog_run(1, plan, self.initial_catalog, head, private={"fresh"})
        self.assertEqual([e["manifest"]["id"] for e in plan["entries"]], ["demo"])
        self.assertEqual([(f["id"], f["stage"]) for f in plan["failed_extensions"]], [("fresh", "visibility")])
        self.assertIs(plan["catalog_update_required"], True)
        # The rest is signed and passes the independent source check.
        signed = self.sign_output(1, output, self.initial_catalog, head)
        body = catalog.verified(signed)[1]
        self.assertEqual({e["manifest"]["id"]: e["manifest"]["version"] for e in body["extensions"]},
                         {"demo": "1.0.1", "other": "2.0.0"})
        self.assertEqual(body["generation"]["deferred_extensions"], {"fresh": ""})
        # The summary names the package and what to do; the run turns red only after the sync.
        status, summary = self.report(1)
        self.assertEqual(status, 1)
        self.assertIn("| fresh | visibility |", summary)
        self.assertIn(publisher.package_settings_url("fresh"), summary)
        self.assertIn("Change visibility > Public", summary)
        self.assertIn("run Extensions Publish", summary)

        # Once public, the next run lists it from the package already pushed, without another source change.
        plan, _, built = self.push_run(2, signed, head)
        self.assertEqual(([e["manifest"]["id"] for e in plan["entries"]], built), (["fresh"], []))
        plan, output = self.catalog_run(2, plan, signed, head)
        body = catalog.verified(self.sign_output(2, output, signed, head))[1]
        self.assertEqual({e["manifest"]["id"] for e in body["extensions"]}, {"demo", "fresh", "other"})
        self.assertNotIn("deferred_extensions", body["generation"])
        self.assertEqual(self.report(2)[0], 0)

    def test_only_a_private_first_release_keeps_the_signed_catalog(self):
        head = self.add_fresh()
        plan, _, _ = self.push_run(1, self.initial_catalog, head)
        plan, output = self.catalog_run(1, plan, self.initial_catalog, head, private={"fresh"})
        self.assertEqual((plan["entries"], plan["catalog_update_required"]), ([], False))
        self.assertEqual((output / "catalog.json").read_bytes(), self.initial_catalog.read_bytes())
        self.assertEqual(self.report(1)[0], 1)

    def test_unreadable_listed_package_still_stops_the_catalog(self):
        # `other` is unchanged and `demo` has an update; both are listed, so a 404 is never a skip.
        self.add_source_change("demo", "demo = 1\n")
        head = self.add_fresh()
        plan, _, _ = self.push_run(1, self.initial_catalog, head)
        plan_path = self.directory / "push-1" / "plan.json"
        before = plan_path.read_bytes()
        for number, listed in enumerate(("other", "demo")):
            with self.subTest(listed=listed), self.assertRaisesRegex(ValueError, "404 for " + listed):
                self.catalog_run(1, plan, self.initial_catalog, head, private={listed})
            self.assertFalse((self.directory / "unsigned-1" / "payload.json").exists())
            self.assertEqual(plan_path.read_bytes(), before)
            (self.directory / "unsigned-1").rename(self.directory / f"stopped-{number}")
        # A new package fails closed too when the failure is anything but the 404.
        with self.assertRaisesRegex(ValueError, "synthetic outage"):
            self.catalog_run(1, plan, self.initial_catalog, head, private={"fresh"},
                             error=ValueError("synthetic outage"))
        self.assertEqual(plan_path.read_bytes(), before)
        (self.directory / "unsigned-1").rename(self.directory / "stopped-outage")
        # Multiple unreadable listed packages are aggregated in sorted order while still failing closed.
        with self.assertRaises(ValueError) as multi:
            self.catalog_run(1, plan, self.initial_catalog, head, private={"other", "demo"})
        self.assertEqual(
            str(multi.exception),
            "GitHub package downloads unavailable for 2 extensions: "
            "demo (synthetic 404 for demo); other (synthetic 404 for other)",
        )
        self.assertFalse((self.directory / "unsigned-1" / "payload.json").exists())
        self.assertEqual(plan_path.read_bytes(), before)

    def test_unreadable_catalog_stops_before_any_package_is_treated_as_new(self):
        head = self.add_fresh()
        plan, _, _ = self.push_run(1, self.initial_catalog, head)
        tampered = self.directory / "tampered.json"
        tampered.write_bytes(self.initial_catalog.read_bytes().replace(b"Other", b"Othes"))
        for number, path in enumerate((self.directory / "absent.json", tampered)):
            with self.subTest(path=path.name), self.assertRaises((ValueError, OSError)):
                self.catalog_run(1, plan, path, head, private={"demo", "fresh", "other"})
            self.assertEqual(self.pages_read, [])
            (self.directory / "unsigned-1").rename(self.directory / f"stopped-{number}")

    def test_failed_first_release_is_not_looked_up(self):
        # It was never pushed, so its missing page must not block the healthy extensions either.
        self.add_source_change("demo", "demo = 1\n")
        head = self.add_fresh()
        plan, _, _ = self.push_run(1, self.initial_catalog, head, fail_id="fresh")
        _, output = self.catalog_run(1, plan, self.initial_catalog, head, private={"fresh"})
        self.assertEqual(sorted(self.pages_read), ["demo", "other"])
        body = catalog.loads((output / "payload.json").read_bytes())
        self.assertEqual({e["manifest"]["id"] for e in body["extensions"]}, {"demo", "other"})

    def test_visibility_skip_is_refused_for_anything_already_listed(self):
        head = self.add_source_change("demo", "demo = 1\n")
        plan, _, _ = self.push_run(1, self.initial_catalog, head)
        original, body = catalog.verified(self.initial_catalog)
        publisher.defer_not_public(plan, ["demo"], False)
        with mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                self.assertRaisesRegex(ValueError, "only a first release"):
            publisher.validate_plan(plan, original, body, head)
        # A renamed package was listed under its old id: skipping it would drop it from the catalog.
        entries = [{"manifest": {"id": "renamed"}, "replaces": "demo"}, {"manifest": {"id": "fresh"}}]
        self.assertEqual(publisher.first_release_ids(entries, body), {"fresh"})

    def test_anonymous_oci_gate_aggregates_multi_package_failures_and_fails_closed(self):
        # 1) generate_payload path via catalog_phase: demo has a corrupted archive blob while other is private (403).
        head = self.add_source_change("demo", "demo = 1\n")
        plan, _, _ = self.push_run(1, self.initial_catalog, head)
        plan_path = self.directory / "push-1" / "plan.json"
        before = plan_path.read_bytes()
        demo_blob_digest = "sha256:" + plan["entries"][0]["packages"][0]["sha256"]
        self.server.blobs[demo_blob_digest] = b"corrupted"

        def mixed_transport(method, url, headers=None, data=None, limit=oci.MAX_BLOB):
            if "/nwverse/persona-extensions/other/" in url:
                return 403, {}, b""
            return self.server(method, url, headers, data, limit)

        output = self.directory / "unsigned-oci-multi"
        args = self.run_args(output, self.initial_catalog, head, "101")
        args.plan, args.refresh_metadata = str(plan_path), False
        real_snapshot = publisher.downloads.snapshot
        with mock.patch.object(publisher, "cutover_gate"), \
                mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                mock.patch.object(publisher.catalog_l10n, "check_present"), \
                mock.patch.object(publisher.catalog_l10n, "check_tag_coverage"), \
                mock.patch.object(publisher.downloads, "snapshot",
                                  side_effect=lambda ids, **kwargs: real_snapshot(
                                      ids, reader=lambda ext_id, pacer=None: 7, **kwargs)):
            with self.assertRaises(ValueError) as caught:
                publisher.catalog_phase(args, lambda path: oci.Registry(path, transport=mixed_transport))
        self.assertEqual(
            str(caught.exception),
            "anonymous OCI verification failed for 2 extensions: "
            "demo (archive blob checksum or size mismatch); "
            "other (OCI GET failed (HTTP 403: package may be private or not yet public))",
        )
        self.assertFalse((output / "payload.json").exists())
        self.assertEqual(plan_path.read_bytes(), before)

        # 2) unchanged_catalog path via catalog_phase: two private packages fail together in sorted order.
        unchanged_plan, _, _ = self.push_run(2, self.initial_catalog, self.initial_sha)
        self.assertIs(unchanged_plan["catalog_update_required"], False)
        unchanged_plan_path = self.directory / "push-2" / "plan.json"
        unchanged_output = self.directory / "unsigned-oci-unchanged"
        unchanged_args = self.run_args(unchanged_output, self.initial_catalog, self.initial_sha, "102")
        unchanged_args.plan, unchanged_args.refresh_metadata = str(unchanged_plan_path), False

        def both_private_transport(method, url, headers=None, data=None, limit=oci.MAX_BLOB):
            if "/nwverse/persona-extensions/demo/" in url:
                return 401, {}, b""
            if "/nwverse/persona-extensions/other/" in url:
                return 403, {}, b""
            return self.server(method, url, headers, data, limit)

        with mock.patch.object(publisher, "cutover_gate"):
            with self.assertRaises(ValueError) as unchanged_caught:
                publisher.catalog_phase(
                    unchanged_args, lambda path: oci.Registry(path, transport=both_private_transport))
        self.assertEqual(
            str(unchanged_caught.exception),
            "anonymous OCI verification failed for 2 extensions: "
            "demo (OCI GET failed (HTTP 401: package may be private or not yet public)); "
            "other (OCI GET failed (HTTP 403: package may be private or not yet public))",
        )
        self.assertFalse((unchanged_output / "catalog.json").exists())
        self.assertFalse((unchanged_output / "payload.json").exists())


class FrozenArchiveRegressions(unittest.TestCase):
    @unittest.skipUnless(os.environ.get("PERSONA_FROZEN_ARCHIVE_AUDIT"), "optional frozen archive evidence is not supplied")
    def test_all_fourteen_original_archives_are_still_installable_and_unchanged(self):
        audit = pathlib.Path(os.environ["PERSONA_FROZEN_ARCHIVE_AUDIT"])
        _, body = catalog.verified(catalog.CATALOG)
        self.assertEqual(len(body["extensions"]), 14)
        for entry in body["extensions"]:
            for descriptor in entry["packages"]:
                name = descriptor["url"].split("/", 1)[1]
                originals = list(audit.glob("*/" + name))
                self.assertEqual(len(originals), 1)
                # Each untrusted archive is copied to its own new empty directory, never executed.
                with tempfile.TemporaryDirectory(prefix="frozen-archive-") as directory:
                    path = pathlib.Path(directory) / name
                    shutil.copyfile(originals[0], path)
                    data = path.read_bytes()
                    publisher.archive_matches(data, descriptor)
                    publisher.check_archive(data, entry["manifest"], platform=catalog.package_platform(descriptor))
                print(entry["manifest"]["id"] + ": frozen archive checksum/size/files PASS")


class WorkflowRegressions(unittest.TestCase):
    def test_each_fixed_artifact_name_overwrites_on_rerun(self):
        text = (catalog.ROOT / ".github/workflows/extensions-publish.yml").read_text()
        publication = text.split("\n  packages:\n", 1)[1]
        uploads = publication.split("uses: actions/upload-artifact@v4")[1:]
        self.assertEqual(len(uploads), 3)
        for block in uploads:
            self.assertIn("overwrite: true", block.split("\n  anonymous:")[0].split("\n  sign:")[0])

    def test_automatic_gate_uses_monorepo_identity_and_extension_paths(self):
        text = (catalog.ROOT / ".github/workflows/extensions-publish.yml").read_text()
        self.assertNotIn("PERSONA_OCI_CUTOVER_READY", text)
        self.assertIn("branches: [main]", text)
        for path in ("extensions/**", "pluginkit/**", "catalog/l10n.json", "scripts/extensions/**",
                     ".github/workflows/extensions-publish.yml"):
            self.assertIn(f"- '{path}'", text)
        self.assertIn('GITHUB_REPOSITORY" != "nwverse/persona"', text)
        self.assertIn('GITHUB_REPOSITORY_ID" != "1448423533"', text)
        self.assertIn('GITHUB_EVENT_NAME" = "workflow_dispatch"', text)
        self.assertIn("--base-catalog persona-extensions.json", text)
        self.assertIn("publish-oci.py validate-run", text)

    def test_version_domain_and_tag_length_are_explicit(self):
        for value in ("01.2.3", "1.2.3-01", "1.2.3-..", "1.2.3+build", "1.2.3_p_linux", "1.2.3-" + "a" * 91):
            with self.subTest(version=value), self.assertRaises(ValueError):
                oci.version_tag(value)
        value = "1.2.3-" + "a" * 90
        self.assertEqual(len(value), 96)
        self.assertLessEqual(len(oci.version_tag(value, "windows-arm64")), 128)
        self.assertTrue(catalog.valid_version(value))
        self.assertFalse(catalog.valid_version("1.2.3-01"))

    def test_identity_shell_allows_push_but_requires_manual_confirmation(self):
        text = (catalog.ROOT / ".github/workflows/extensions-publish.yml").read_text()
        gate = text.split("\n  gate:\n", 1)[1].split("\n  packages:\n", 1)[0]
        script = gate.split("        run: |\n", 1)[1]
        next_step = script.find("\n      - ")
        if next_step != -1:
            script = script[:next_step]
        script = "\n".join(line[10:] if line.startswith(" " * 10) else line
                           for line in script.splitlines())
        main = "refs/heads/main"
        source = "nwverse/persona"
        source_id = "1448423533"
        cases = [
            ("push", source, source_id, main, "", 0),
            ("push", "nwverse/persona-extensions", "1449704212", main, "", 1),
            ("push", source, "123", main, "", 1),
            ("push", source, source_id, "refs/heads/feat/example", "", 1),
            ("push", source, source_id, "refs/tags/main", "", 1),
            ("workflow_dispatch", source, source_id, main, "false", 1),
            ("workflow_dispatch", source, source_id, main, "true", 0),
            ("workflow_dispatch", source, source_id, "refs/heads/feat/example", "true", 1),
        ]
        for number, (event, repository, repository_id, ref, confirm, status) in enumerate(cases):
            env = dict(os.environ, PATH="/usr/bin:/bin", GITHUB_EVENT_NAME=event,
                       GITHUB_REPOSITORY=repository, GITHUB_REPOSITORY_ID=repository_id,
                       GITHUB_REF=ref, CONFIRM=confirm)
            result = subprocess.run(["/bin/bash", "-e", "-c", script], cwd=catalog.ROOT, env=env,
                                    capture_output=True, timeout=10)
            with self.subTest(event=event, ref=ref, repo=repository, number=number):
                self.assertEqual(result.returncode, status, result.stderr.decode())

    def test_hub_platforms_field_is_the_only_platform_field(self):
        # The hub reads `platforms`; it ignores a singular `platform` and would install the package anywhere.
        self.assertEqual(catalog.package_platform({}), "any")
        self.assertEqual(catalog.package_platform({"platforms": ["linux-arm64"]}), "linux-arm64")
        for package in ({"platform": "linux-amd64"}, {"platform": "any"}, {"platforms": ["any"]}, {"platforms": "linux-amd64"},
                        {"platforms": ["linux-amd64", "linux-arm64"]}, {"platforms": []}, {"platforms": ["plan9-amd64"]}):
            with self.subTest(package=package), self.assertRaises(ValueError):
                catalog.package_platform(package)

    def test_unchanged_plan_reuses_verified_catalog_without_signing(self):
        with tempfile.TemporaryDirectory(prefix="noop-plan-") as directory:
            root = pathlib.Path(directory)
            plan = root / "plan.json"
            plan.write_bytes(catalog.encode({"catalog_update_required": False, "entries": [], "removed_ids": []}))
            catalog_path = root / "persona-extensions.json"
            catalog_path.write_bytes(b"signed-envelope")
            args = argparse.Namespace(plan=str(plan), catalog=str(catalog_path), head_sha="0" * 40,
                                      refresh_metadata=False, output=str(root / "out"))
            with mock.patch.object(publisher, "cutover_gate"), \
                    mock.patch.object(publisher, "unchanged_catalog", return_value=b"signed-envelope") as unchanged, \
                    mock.patch.object(publisher.catalog, "verified", return_value=(b"raw-payload", {})), \
                    mock.patch.object(publisher, "generate_payload") as generate:
                publisher.catalog_phase(args)
                generate.assert_not_called()
                self.assertEqual(unchanged.call_args.args[1:3], (str(catalog_path), "0" * 40))
            self.assertEqual((root / "out/catalog.json").read_bytes(), b"signed-envelope")
            self.assertEqual((root / "out/payload.json").read_bytes(), b"raw-payload")

    def test_version_platform_tuple_is_injective(self):
        self.assertNotEqual(oci.version_tag("1.2.3", "linux-amd64"), oci.version_tag("1.2.3-linux-amd64", "any"))
        self.assertNotEqual(oci.filename("demo", "1.2.3", "linux-amd64"), oci.filename("demo", "1.2.3-linux-amd64", "any"))
        self.assertEqual(oci.version_tag("1.2.3"), "1.2.3")
        self.assertEqual(oci.filename("demo", "1.2.3"), "demo-1.2.3.tar.gz")

    def test_freshness_shell_allows_non_extension_main_advances_and_blocks_stale_extension_commits(self):
        text = (catalog.ROOT / ".github/workflows/extensions-publish.yml").read_text()
        gate = text.split("\n  gate:\n", 1)[1].split("\n  packages:\n", 1)[0]
        step = gate.split("Verify extension publish paths match the current main tip", 1)[1]
        script = step.split("        run: |\n", 1)[1]
        next_step = script.find("\n      - ")
        if next_step != -1:
            script = script[:next_step]
        script = "\n".join(line[10:] if line.startswith(" " * 10) else line
                           for line in script.splitlines())
        with tempfile.TemporaryDirectory(prefix="freshness-gate-") as directory:
            root = pathlib.Path(directory)
            origin = root / "origin.git"
            work = root / "work"
            subprocess.run(["git", "init", "--bare", str(origin)], check=True, capture_output=True)
            subprocess.run(["git", "clone", str(origin), str(work)], check=True, capture_output=True)
            git_env = dict(os.environ, GIT_AUTHOR_NAME="Test", GIT_AUTHOR_EMAIL="test@example.com",
                           GIT_COMMITTER_NAME="Test", GIT_COMMITTER_EMAIL="test@example.com")

            def commit(rel, content, msg):
                target = work / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(content)
                subprocess.run(["git", "-C", str(work), "add", rel], check=True, capture_output=True)
                subprocess.run(["git", "-C", str(work), "commit", "-m", msg], check=True, env=git_env, capture_output=True)
                return subprocess.check_output(["git", "-C", str(work), "rev-parse", "HEAD"]).decode().strip()

            base = commit("extensions/demo/persona-extension.json", '{"version":"1.0.0"}\n', "base")
            non_ext = commit("web/src/app.ts", "export const x = 1;\n", "unrelated web change")
            ext_bump = commit("extensions/demo/persona-extension.json", '{"version":"1.0.1"}\n', "extension bump")
            subprocess.run(["git", "-C", str(work), "push", "origin", "HEAD:main"], check=True, capture_output=True)

            # Diverged commit not on main ancestry.
            subprocess.run(["git", "-C", str(work), "checkout", "-b", "side", base], check=True, capture_output=True)
            diverged = commit("web/src/side.ts", "export const y = 2;\n", "diverged side commit")

            def run_gate(github_sha, main_sha):
                env = dict(os.environ, GITHUB_SHA=github_sha, MAIN_SHA=main_sha)
                return subprocess.run(["/bin/bash", "-e", "-c", script], cwd=work, env=env,
                                      capture_output=True, text=True, timeout=15)

            # Non-extension advance on main passes.
            ok = run_gate(base, non_ext)
            self.assertEqual(ok.returncode, 0, ok.stderr)

            # Extension path change between GITHUB_SHA and main_sha fails closed.
            stale = run_gate(base, ext_bump)
            self.assertNotEqual(stale.returncode, 0)
            self.assertIn("extensions/demo/persona-extension.json", stale.stderr)

            # Non-ancestor (diverged) commit fails closed even with no extension changes.
            not_ancestor = run_gate(diverged, non_ext)
            self.assertNotEqual(not_ancestor.returncode, 0)
            self.assertIn("not an ancestor", not_ancestor.stderr)

    def test_cli_exception_handler_never_prints_empty_detail_for_missing(self):
        source = (catalog.ROOT / "scripts/extensions/publish-oci.py").read_text()
        self.assertIn("detail = str(error) or type(error).__name__", source)
        result = subprocess.run(
            [sys.executable, "-I", "-c",
             "import sys, pathlib; sys.path.insert(0, str(pathlib.Path('scripts/extensions').resolve())); "
             "import oci; "
             "err = oci.Missing(''); "
             "detail = str(err) or type(err).__name__; "
             "assert detail == 'Missing', detail; "
             "err2 = oci.Missing(); "
             "assert str(err2) == 'OCI resource not found', str(err2)"],
            cwd=catalog.ROOT,
            capture_output=True,
            text=True,
            timeout=10,
        )
        self.assertEqual(result.returncode, 0, result.stderr)


if __name__ == "__main__":
    unittest.main()
