#!/usr/bin/env python3
"""Publisher identity, cleaned archive provenance, saved-plan resume and public gates (synthetic only)."""
import argparse
import contextlib
import copy
import importlib.util
import io
import os
import pathlib
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import oci
from test_support import CatalogFixture, archive, isolated_environ


def load(name, filename):
    spec = importlib.util.spec_from_file_location(name, pathlib.Path(__file__).with_name(filename))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


publisher = load("publish_oci", "publish-oci.py")
fake_oci = load("test_oci", "test-oci.py")
SHA = "1" * 40


class ManagedSecretsCompatibilityTests(unittest.TestCase):
    def setUp(self):
        self.old = {"id": "demo", "version": "1.0.0", "engines": {"persona": ">=202612071708"},
                    "permissions": {"secrets": {"keys": ["example"]}}}
        self.fixed = dict(self.old, version="1.0.1", engines={"persona": ">=202612141557"})

    def test_new_sources_must_declare_the_managed_secrets_build(self):
        for engines in ({}, {"persona": ">=202612141556"}, {"persona": "<202701010000"}):
            with self.subTest(engines=engines), self.assertRaisesRegex(ValueError, "permissions.secrets"):
                catalog.check_source_release(dict(self.old, engines=engines), None)
        catalog.check_source_release(self.fixed, None)
        # Top-level user-supplied secrets predate the managed permission.
        catalog.check_source_release({"version": "1.0.0", "secrets": [{"name": "example"}]}, None)

    def test_repair_does_not_retain_an_unreadable_rename_as_the_baseline(self):
        previous = {"manifest": self.old, "packages": ["old"], "replaces": "former"}
        current = {"manifest": self.fixed, "packages": ["new"], "replaces": "former"}
        catalog.check_source_release(self.fixed, previous)
        self.assertEqual(publisher.published_entry(current, previous), current)
        with self.assertRaisesRegex(ValueError, "strictly newer"):
            catalog.check_source_release(dict(self.fixed, version="1.0.0"), previous)

    def test_readable_baselines_keep_their_packages_and_translations(self):
        legacy = dict(self.old)
        del legacy["permissions"]
        for base in (legacy, self.fixed):
            previous = {"manifest": base, "packages": ["old"], "l10n": {"en": {"name": "Demo"}}}
            current = {"manifest": dict(self.fixed, version="1.1.0", engines={"persona": ">=202612142114"}),
                       "packages": ["new"], "replaces": "former"}
            entry = publisher.published_entry(current, previous)
            self.assertEqual(catalog.release_fields(entry), previous)
            self.assertEqual(entry["releases"], [catalog.release_fields(current)])
            self.assertEqual(entry["replaces"], "former")


class SpeechProviderCompatibilityTests(unittest.TestCase):
    def setUp(self):
        # The live signed baseline is volc 1.0.0: the old floor and neither the root directive nor the permission.
        self.old = {"id": "volc", "version": "1.0.0", "engines": {"persona": ">=202611272113"},
                    "permissions": {"network": ["openspeech.bytedance.com"]}}
        self.current = {
            "id": "volc", "version": "1.0.2", "engines": {"persona": ">=202612131627"},
            "permissions": {"hub": ["speech.provide"], "network": ["openspeech.bytedance.com"]},
            "configuration": {"type": "object", "x-speech-provider": {
                "credential": "key", "meeting_transcription": "volc"},
                "properties": {"read_answers": {"type": "boolean", "default": True}}},
        }

    def test_new_sources_must_declare_the_speech_provider_build(self):
        # Either binding alone (the root configuration directive or the hub permission) requires the build.
        for manifest in (
            dict(self.current, engines={"persona": ">=202612131626"}),
            dict(self.current, configuration={"type": "object", "x-speech-provider": {}},
                 engines={"persona": ">=202612131626"}),
            dict(self.current, configuration=None,
                 permissions={"hub": ["speech.provide"]}, engines={"persona": ">=202612131626"}),
            dict(self.current, engines={"persona": "<202701010000"}),
        ):
            with self.subTest(engines=manifest.get("engines")), \
                    self.assertRaisesRegex(ValueError, "x-speech-provider / speech.provide"):
                catalog.check_source_release(manifest, None)
        # The exact first supporting build clears the floor guard; the real 1.0.0 -> 1.0.2 pair is checked below.
        catalog.check_source_release(self.current, {"manifest": self.old})

    def test_volc_1_0_2_keeps_1_0_0_as_the_top_level_baseline(self):
        previous = {"manifest": self.old, "packages": ["old"], "l10n": {"en": {"name": "Volc"}}}
        current = {"manifest": self.current, "packages": ["new"]}
        catalog.check_source_release(self.current, previous)
        entry = publisher.published_entry(current, previous)
        # The old clean manifest stays the top-level release every Hub parses first; 1.0.2 is the alternative.
        self.assertEqual(entry["manifest"]["version"], "1.0.0")
        self.assertEqual(entry["manifest"]["engines"]["persona"], ">=202611272113")
        self.assertEqual(entry["packages"], ["old"])
        self.assertEqual(entry["l10n"], {"en": {"name": "Volc"}})
        self.assertEqual(len(entry["releases"]), 1)
        release = entry["releases"][0]
        self.assertEqual(release["manifest"]["version"], "1.0.2")
        self.assertEqual(release["manifest"]["engines"]["persona"], ">=202612131627")
        self.assertEqual(release["packages"], ["new"])
        # The retained top-level manifest passes the pre-#14833 schema, the alternative the modern one.
        catalog.check_manifest_schema(entry["manifest"], compatibility=True)
        catalog.check_manifest_schema(release["manifest"], compatibility=False)

    def test_an_understated_speech_previous_is_not_retained_as_baseline(self):
        # A previous top-level that already binds speech below the supporting build is itself unreadable by old
        # Hubs, so it must not be retained verbatim as the compatibility baseline.
        bad_previous = {"manifest": dict(self.current, version="1.0.1",
                                         engines={"persona": ">=202611272113"})}
        self.assertFalse(catalog.needs_fallback(self.current, bad_previous))
        clean_previous = {"manifest": self.old}
        self.assertTrue(catalog.needs_fallback(self.current, clean_previous))
        # The low-floor declaration is rejected outright even when supplied as the source manifest.
        with self.assertRaisesRegex(ValueError, "x-speech-provider / speech.provide"):
            catalog.check_source_release(bad_previous["manifest"], None)


class PublisherTests(CatalogFixture, unittest.TestCase):
    def setUp(self):
        super().setUp()
        self.candidate = copy.deepcopy(self.entry)
        self.candidate["manifest"]["version"] = "2.0.0"
        self.entry["packages"][0]["url"] = "oci:ghcr.io/" + oci.repository("demo") + "@sha256:" + "1" * 64
        self.write_signed(self.body)
        for name, value in (("ids", ["demo"]), ("packaged", self.candidate["manifest"]), ("tags", self.candidate["tags"])):
            patch = mock.patch.object(publisher.manifests, name, return_value=value)
            patch.start()
            self.addCleanup(patch.stop)
        self.server = fake_oci.FakeRegistry()
        self.candidate["packages"] = [self.registry_package(self.candidate["manifest"])]
        raw, _ = catalog.verified(self.catalog_path)
        self.plan = {"repository_id": publisher.SOURCE_REPOSITORY_ID, "head_sha": SHA, "mode": "versions",
                     "base_payload_sha256": oci.digest(raw), "entries": [self.candidate], "release_receipts": [],
                     "removed_ids": [], "catalog_update_required": True}

    def registry_package(self, manifest):
        data = archive(manifest)
        extension_id, version = manifest["id"], manifest["version"]
        encoded = oci.manifest_bytes(oci.manifest(extension_id, version, oci.digest(data), len(data)))
        ref = oci.digest(encoded)
        self.server.blobs.update({oci.digest(data): data, oci.digest(oci.EMPTY_CONFIG): oci.EMPTY_CONFIG})
        self.server.manifests.update({version: encoded, ref: encoded})
        return {"url": oci.package_url(extension_id, ref), "sha256": oci.digest(data)[7:], "size": len(data)}

    def args(self, **changes):
        values = dict(repository=publisher.SOURCE_REPOSITORY, repository_id=publisher.SOURCE_REPOSITORY_ID,
                      ref="refs/heads/main", head_sha=SHA, confirm_cutover=True, run_id="123")
        values.update(changes)
        return argparse.Namespace(**values)

    def test_cutover_identity_gate_before_api_or_credentials(self):
        for args in (self.args(repository="nwverse/persona-extensions-next"),
                     self.args(repository=publisher.DISTRIBUTION_REPOSITORY,
                               repository_id=publisher.DISTRIBUTION_REPOSITORY_ID),
                     self.args(repository_id=123),
                     self.args(ref="untrusted"), self.args(ref="main"), self.args(ref="refs/tags/main"),
                     self.args(confirm_cutover=False)):
            with mock.patch.object(publisher, "gh") as gh:
                with self.assertRaises(ValueError):
                    publisher.cutover_gate(args)
                gh.assert_not_called()

    def test_cutover_gate_requires_actual_remote_id(self):
        with mock.patch.object(publisher, "gh", return_value=catalog.encode({"full_name": publisher.SOURCE_REPOSITORY, "id": 123})):
            with self.assertRaisesRegex(ValueError, "cutover"):
                publisher.cutover_gate(self.args())
        for ref in publisher.TRUSTED_BRANCHES:
            publisher.identity(publisher.SOURCE_REPOSITORY, publisher.SOURCE_REPOSITORY_ID, "refs/heads/" + ref)

    def test_cleaned_release_checksum_mismatch_fails(self):
        package = {"sha256": oci.digest(b"cleaned")[7:], "size": 7}
        publisher.archive_matches(b"cleaned", package)
        for data in (b"former repository bytes", b"cleaned "):
            with self.assertRaisesRegex(ValueError, "checksum"):
                publisher.archive_matches(data, package)

    def test_release_metadata_mismatch_never_downloads(self):
        package = dict(self.entry["packages"][0], url="release:demo-v1.2.3/demo-1.2.3.tar.gz")
        remote = {"id": 1, "tag_name": "demo-v1.2.3", "assets": [{"id": 2, "name": "demo-1.2.3.tar.gz", "digest": "sha256:" + "2" * 64, "size": 3}]}
        with mock.patch.object(publisher, "gh", return_value=catalog.encode(remote)) as gh:
            with self.assertRaisesRegex(ValueError, "metadata"):
                publisher.cleaned_archive("synthetic/source", self.entry, package, self.directory)
            self.assertEqual(gh.call_count, 1)

    def test_cleaned_descriptive_drift_is_reported_not_rebuilt(self):
        manifest = dict(self.entry["manifest"], description="Scrubbed description")
        data = archive(manifest)
        self.assertEqual(publisher.check_archive(data, self.entry["manifest"]), ["description"])
        with self.assertRaisesRegex(ValueError, "new-version"):
            publisher.check_archive(data, self.entry["manifest"], strict=True)

    def test_archive_identity_and_missing_platform_binary_fail(self):
        with self.assertRaisesRegex(ValueError, "identity"):
            publisher.check_archive(archive(dict(self.entry["manifest"], version="9.0.0")), self.entry["manifest"])
        m = dict(self.entry["manifest"], runtime={"command": {"linux-amd64": "bin/demo-linux-amd64"}})
        with self.assertRaisesRegex(ValueError, "binary"):
            publisher.check_archive(archive(m), m)

    def test_string_runtime_launcher_is_verified_on_every_package_platform(self):
        m = dict(self.entry["manifest"], runtime={"command": "bin/demo"})
        data = archive(m, [("bin/demo", b"#!/bin/sh\n", 0o755)])
        for platform in ("any", "linux-amd64", "darwin-arm64"):
            with self.subTest(platform=platform):
                self.assertEqual(publisher.check_archive(data, m, strict=True, platform=platform), [])

    def test_string_runtime_launcher_must_be_a_safe_executable_regular_file(self):
        m = dict(self.entry["manifest"], runtime={"command": "bin/demo"})
        for files in ([], [("bin/demo", b"launcher", 0o644)]):
            with self.subTest(files=files), self.assertRaisesRegex(ValueError, "binary"):
                publisher.check_archive(archive(m, files), m)
        for command in ("", "../outside", "/absolute"):
            invalid = dict(m, runtime={"command": command})
            with self.subTest(command=command), self.assertRaisesRegex(ValueError, "binary"):
                publisher.check_archive(archive(invalid), invalid)

    def test_skill_programs_must_all_be_executable_regular_files(self):
        programs = {"tool": {"linux-amd64": "bin/tool-linux-amd64", "windows-amd64": "bin/tool-windows-amd64.exe"}}
        m = dict(self.entry["manifest"], contributes={"skills": [
            {"id": "demo-skill", "dir": "skills/demo", "agents": True, "programs": programs}]})
        skill = ("skills/demo/SKILL.md", b"# Demo\n", 0o644)
        linux = ("bin/tool-linux-amd64", b"\x7fELF", 0o755)
        windows = ("bin/tool-windows-amd64.exe", b"MZ", 0o755)
        # Programs ship to other computers: every declared build is checked whatever the package's platform.
        for platform in ("any", "linux-amd64", "darwin-arm64"):
            with self.subTest(platform=platform):
                self.assertEqual(publisher.check_archive(archive(m, [skill, linux, windows]), m, strict=True,
                                                         platform=platform), [])
        for files in ([skill, linux], [skill, windows], [skill, linux, ("bin/tool-windows-amd64.exe", b"MZ", 0o644)]):
            with self.subTest(files=[f[0] for f in files]), self.assertRaisesRegex(ValueError, "binary"):
                publisher.check_archive(archive(m, files), m)
        unsafe = dict(m, contributes={"skills": [dict(m["contributes"]["skills"][0],
                                                     programs={"tool": {"linux-amd64": "../tool"}})]})
        with self.assertRaisesRegex(ValueError, "binary"):
            publisher.check_archive(archive(unsafe, [skill, linux]), unsafe)
        for shape in (["bin/tool"], {"tool": "bin/tool"}):
            bad = dict(m, contributes={"skills": [dict(m["contributes"]["skills"][0], programs=shape)]})
            with self.subTest(shape=shape), self.assertRaisesRegex(ValueError, "programs"):
                publisher.check_archive(archive(bad, [skill, linux, windows]), bad)

    def test_invalid_runtime_command_shapes_fail_closed(self):
        for command in (None, ["bin/demo"], 123):
            m = dict(self.entry["manifest"], runtime={"command": command})
            with self.subTest(command=command), self.assertRaisesRegex(ValueError, "runtime command"):
                publisher.check_archive(archive(m), m)

    def test_saved_plan_anonymous_gate_outputs_digest_pinned_payload(self):
        calls = []
        def factory(path):
            calls.append(path)
            return oci.Registry(path, transport=self.server)
        with mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic-unused", GH_TOKEN="synthetic-unused"), clear=True):
            result = catalog.loads(publisher.generate_payload(self.plan, self.catalog_path, SHA, factory))
        self.assertEqual(result["extensions"], [self.candidate])
        self.assertEqual(calls, [oci.repository("demo")])
        token_call = next(c for c in self.server.calls if "/token?" in c[1])
        self.assertNotIn("Authorization", token_call[2])

    def test_publish_preserves_one_signed_baseline_until_the_floor_returns(self):
        old = self.entry["manifest"]
        old["engines"] = {"persona": ">=202611230000"}
        self.entry["packages"] = [self.registry_package(old)]
        self.entry["l10n"] = {"en": {"name": "Compatible demo"}}
        baseline = copy.deepcopy(catalog.release_fields(self.entry))
        body = self.body
        factory = lambda path: oci.Registry(path, transport=self.server)
        for version, requirement, fallback in (
            ("2.0.0", ">=202611260000", True),
            ("2.1.0", ">=202611260000", True),
            ("2.2.0", ">=202611250000 <202701010000", True),
            ("3.0.0", ">=202611230000", False),
            ("3.1.0", None, False),
        ):
            with self.subTest(version=version):
                raw, _ = self.write_signed(body)
                manifest = self.candidate["manifest"]
                manifest["version"] = version
                if requirement:
                    manifest["engines"] = {"persona": requirement}
                else:
                    manifest.pop("engines")
                if fallback:
                    manifest["configuration"] = {"type": "object", "properties": {
                        "example": {"type": "string", "section": "advanced"},
                    }}
                else:
                    manifest.pop("configuration", None)
                self.candidate["packages"] = [self.registry_package(manifest)]
                plan = dict(self.plan, base_payload_sha256=oci.digest(raw))
                body = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA, factory))
                entry = body["extensions"][0]
                if fallback:
                    self.assertEqual(catalog.release_fields(entry), baseline)
                    self.assertEqual(entry["releases"], [catalog.release_fields(self.candidate)])
                else:
                    self.assertEqual(entry, self.candidate)
                raw, _ = self.write_signed(body)
                self.assertEqual(publisher.desired_entries(body, "versions"), [])
                unchanged = dict(plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False)
                self.server.calls.clear()
                self.assertEqual(publisher.unchanged_catalog(unchanged, self.catalog_path, SHA, factory),
                                 self.catalog_path.read_bytes())
                if fallback:
                    old_digest = "sha256:" + baseline["packages"][0]["sha256"]
                    new_digest = "sha256:" + self.candidate["packages"][0]["sha256"]
                    for ref in (old_digest, new_digest):
                        self.assertTrue(any(call[1].endswith("/blobs/" + ref) for call in self.server.calls))

    def test_new_extension_with_a_floor_stays_single(self):
        self.candidate["manifest"]["engines"] = {"persona": ">=202611260000"}
        self.candidate["packages"] = [self.registry_package(self.candidate["manifest"])]
        raw, _ = self.write_signed(dict(self.body, extensions=[]))
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw))
        body = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA,
            lambda path: oci.Registry(path, transport=self.server)))
        self.assertEqual(body["extensions"], [self.candidate])

    def test_nested_metadata_update_reuses_current_package_and_translations(self):
        current = self.candidate["manifest"]
        current["engines"] = {"persona": ">=202611260000"}
        release = dict(catalog.release_fields(self.candidate), l10n={"en": {"name": "New demo"}})
        self.entry["releases"] = [release]
        with mock.patch.object(publisher.manifests, "tags", return_value=["new"]):
            self.assertEqual(publisher.desired_entries(self.body, "versions"), [dict(release, tags=["new"])])

    def test_image_capture_does_not_raise_the_json_gate_limit(self):
        payload = b" " * (publisher.MANIFEST_MOST + 1)
        data = archive(self.candidate["manifest"], [("assistant/gate.png", payload, 0o644), ("assets/icon.png", payload, 0o644)])
        _, _, saved = publisher.scan_archive(data, "demo", capture={"assistant/gate.png"}, image_capture={"assets/icon.png"})
        self.assertNotIn("assistant/gate.png", saved)
        self.assertIn("assets/icon.png", saved)

    def test_anonymous_archive_icon_matches_trusted_source_bytes(self):
        icon_tests = load("test_icons", "test-icons.py")
        expected = icon_tests.png()
        source = self.directory / "extensions/demo/assets"
        source.mkdir(parents=True)
        (source / "icon.png").write_bytes(expected)
        entry = dict(self.candidate, icon="assets/icon.png")
        with mock.patch.object(catalog, "ROOT", self.directory):
            publisher.check_entry_archive(archive(entry["manifest"], [("assets/icon.png", expected, 0o644)]), entry, strict=True)
            with self.assertRaisesRegex(ValueError, "missing its icon"):
                publisher.check_entry_archive(archive(entry["manifest"]), entry)
            with self.assertRaisesRegex(ValueError, "differs from trusted source"):
                publisher.check_entry_archive(archive(entry["manifest"], [("assets/icon.png", icon_tests.png(512, 512), 0o644)]), entry)

    def test_changed_publication_adds_exact_signed_download_snapshot(self):
        metadata = {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"demo": 456}}
        result = catalog.loads(publisher.generate_payload(self.plan, self.catalog_path, SHA,
            lambda p: oci.Registry(p, transport=self.server), metadata=metadata))
        self.assertEqual(result["extensions"][0]["downloads"], 456)
        self.assertEqual(result["downloads_updated_at"], metadata["downloads_updated_at"])
        self.assertEqual(result["generation"]["source_inventory_hash"],
                         catalog.inventory_hash([catalog.entry_inventory(self.candidate)]))

    def test_metadata_only_refresh_reuses_packages_and_generates_new_payload(self):
        demo_l10n = {"demo": {"en": {"name": "Demo", "description": "Synthetic English copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "合成の日本語コピー。", "tags": ["デモ"]}}}
        # The signed catalog already carries the registry text, so the l10n drift signal is false and the
        # empty plan stays catalog_update_required=False; refresh_metadata still forces generation.
        self.candidate["l10n"] = copy.deepcopy(demo_l10n["demo"])
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False)
        args = self.args(plan=str(self.directory / "plan.json"), output=str(self.directory / "refreshed"),
                         catalog=str(self.catalog_path), refresh_metadata=True)
        pathlib.Path(args.plan).write_bytes(catalog.encode(plan))
        metadata = {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"demo": 123},
                    "not_public": []}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.downloads, "snapshot", return_value=metadata):
            publisher.catalog_phase(args, lambda p: oci.Registry(p, transport=self.server))
        result = catalog.loads((self.directory / "refreshed/payload.json").read_bytes())
        self.assertEqual(result["extensions"][0]["downloads"], 123)
        self.assertEqual(result["extensions"][0]["packages"], self.candidate["packages"])
        self.assertEqual(result["extensions"][0]["l10n"], demo_l10n["demo"])
        self.assertFalse((self.directory / "refreshed/catalog.json").exists())
        self.assertFalse(any(c[0] in ("POST", "PUT", "DELETE") for c in self.server.calls))

    def test_l10n_registry_only_drift_empty_plan_still_generates_payload(self):
        # A registry-only translation change has no version entries or removed ids, but must still
        # regenerate the catalog; the plan flag is set as push() computes it.
        demo_l10n = {"demo": {"en": {"name": "Demo EN", "description": "New English marketplace copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "新しい日本語の説明。", "tags": ["デモ"]}}}
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], removed_ids=[],
                    catalog_update_required=True)
        args = self.args(plan=str(self.directory / "plan-l10n.json"),
                         output=str(self.directory / "l10n-out"), catalog=str(self.catalog_path))
        pathlib.Path(args.plan).write_bytes(catalog.encode(plan))
        metadata = {"downloads_updated_at": "2026-01-02T03:04:05Z", "downloads": {"demo": 9},
                    "not_public": []}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.downloads, "snapshot", return_value=metadata), \
             mock.patch.object(publisher, "generate_payload", wraps=publisher.generate_payload) as generate:
            publisher.catalog_phase(args, lambda p: oci.Registry(p, transport=self.server))
        self.assertTrue(generate.called, "catalog_phase must call generate_payload for l10n-only drift")
        payload_path = self.directory / "l10n-out" / "payload.json"
        self.assertTrue(payload_path.exists())
        result = catalog.loads(payload_path.read_bytes())
        self.assertEqual(result["extensions"][0]["l10n"], demo_l10n["demo"])
        self.assertEqual(result["extensions"][0]["downloads"], 9)

    def test_validate_plan_rejects_l10n_drift_signal_mismatch(self):
        # The empty version plan must really be empty: sign the candidate (the same 2.0.0 manifest the
        # source mocks return) so desired_entries() has no version difference. The only drift is the
        # registry translations absent from the signed catalog.
        demo_l10n = {"demo": {"en": {"name": "Demo EN", "description": "New copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "新しい説明。", "tags": ["デモ"]}}}
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        _, raw_body = catalog.verified(self.catalog_path)
        with mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n):
            self.assertEqual(publisher.desired_entries(raw_body, "versions"), [])
            plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], removed_ids=[],
                        catalog_update_required=False)
            with self.assertRaisesRegex(ValueError, "catalog-update signal"):
                publisher.validate_plan(plan, raw, raw_body, SHA)

    def test_push_plan_flag_includes_registry_l10n_drift_with_empty_versions(self):
        # push() itself must compute the l10n drift signal when the version plan is empty; it must not
        # construct a registry client because there are no package entries to publish or verify.
        demo_l10n = {"demo": {"en": {"name": "Demo EN", "description": "New copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "新しい説明。", "tags": ["デモ"]}}}
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        self.write_signed(self.body)
        output = self.directory / "push-l10n"
        args = self.args(mode="versions", output=str(output), catalog=str(self.catalog_path))
        env = {**os.environ, "GHCR_TOKEN": "synthetic-token", "GITHUB_ACTOR": "synthetic-user"}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.oci, "Registry") as registry_cls, \
             mock.patch.dict(os.environ, env, clear=True):
            publisher.push(args)
        plan = catalog.loads((output / "plan.json").read_bytes())
        self.assertEqual(plan["entries"], [])
        self.assertEqual(plan["removed_ids"], [])
        self.assertIs(plan["catalog_update_required"], True)
        registry_cls.assert_not_called()

    def test_downloads_failure_prevents_payload_output(self):
        args = self.args(plan=str(self.directory / "plan.json"), output=str(self.directory / "failed"), catalog=str(self.catalog_path))
        pathlib.Path(args.plan).write_bytes(catalog.encode(self.plan))
        demo_l10n = {"demo": {"en": {"name": "Demo", "description": "Synthetic English copy.", "tags": ["Demo"]},
                               "ja": {"name": "デモ", "description": "合成の日本語コピー。", "tags": ["デモ"]}}}
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value=demo_l10n), \
             mock.patch.object(publisher.downloads, "snapshot", side_effect=ValueError("synthetic unavailable")):
            with self.assertRaisesRegex(ValueError, "unavailable"):
                publisher.catalog_phase(args, lambda p: oci.Registry(p, transport=self.server))
        self.assertFalse((self.directory / "failed/payload.json").exists())

    def test_tags_only_platform_catalog_update_verifies_without_reupload(self):
        m = dict(self.entry["manifest"], runtime={"command": {"linux-amd64": "bin/linux", "darwin-arm64": "bin/mac"}})
        packages = []
        for platform, path in m["runtime"]["command"].items():
            data = archive(m, [(path, b"binary", 0o755)])
            obj = oci.manifest("demo", m["version"], oci.digest(data), len(data), platform)
            encoded = oci.manifest_bytes(obj)
            ref = oci.digest(encoded)
            self.server.blobs[oci.digest(data)] = data
            self.server.manifests[ref] = encoded
            packages.append({"url": oci.package_url("demo", ref), "sha256": oci.digest(data)[7:],
                             "size": len(data), "platforms": [platform]})
        self.entry.update(manifest=m, packages=packages)
        raw, _ = self.write_signed(self.body)
        changed = dict(copy.deepcopy(self.entry), tags=["new"])
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[changed])
        with mock.patch.object(publisher.manifests, "packaged", return_value=m), \
             mock.patch.object(publisher.manifests, "tags", return_value=["new"]):
            result = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA,
                                                             lambda p: oci.Registry(p, transport=self.server)))
        self.assertEqual(result["extensions"], [changed])
        self.assertEqual(result["extensions"][0]["packages"], packages)
        self.assertEqual(result["generation"]["base_catalog_hash"], oci.digest(raw))
        self.assertEqual(result["generation"]["source_commit"], SHA)
        self.assertFalse(any(c[0] in ("POST", "PUT", "DELETE") for c in self.server.calls))

    def test_actual_remote_gate_rejects_wrong_checkout_before_credentials(self):
        remote = {"full_name": publisher.SOURCE_REPOSITORY, "id": publisher.SOURCE_REPOSITORY_ID}
        with mock.patch.object(publisher, "gh", return_value=catalog.encode(remote)), \
             mock.patch.object(publisher.index, "git", return_value=("2" * 40).encode()):
            with self.assertRaisesRegex(ValueError, "checkout"):
                publisher.cutover_gate(self.args())

    def test_private_registry_blocks_payload_generation(self):
        self.server.failure = 403
        with self.assertRaisesRegex(ValueError, "403"):
            publisher.generate_payload(self.plan, self.catalog_path, SHA, lambda p: oci.Registry(p, transport=self.server))

    def test_partial_stale_or_foreign_plan_fails_before_registry(self):
        for change in ({"entries": []}, {"head_sha": "2" * 40}, {"repository_id": 123},
                       {"base_payload_sha256": "sha256:" + "2" * 64}, {"mode": "unknown"}):
            plan = dict(self.plan, **change)
            factory = mock.Mock()
            with self.assertRaises(ValueError):
                publisher.generate_payload(plan, self.catalog_path, SHA, factory)
            factory.assert_not_called()

    def test_plan_manifest_tampering_fails(self):
        plan = copy.deepcopy(self.plan)
        plan["entries"][0]["manifest"]["name"] = "Tampered"
        raw, body = catalog.verified(self.catalog_path)
        with self.assertRaisesRegex(ValueError, "manifest"):
            publisher.validate_plan(plan, raw, body, SHA)

    def test_existing_version_resumes_without_rebuilding(self):
        registry = oci.Registry(oci.repository("demo"), "synthetic", "synthetic", transport=self.server)
        package = publisher.reuse_version(registry, self.candidate)
        self.assertEqual(package, self.candidate["packages"][0])
        self.assertFalse(any(c[0] in ("POST", "PUT") for c in self.server.calls))

    def test_unchanged_catalog_reverifies_and_reuses_exact_signature(self):
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        plan = dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False)
        with mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic-unused"), clear=True):
            result = publisher.unchanged_catalog(plan, self.catalog_path, SHA,
                                                 lambda path: oci.Registry(path, transport=self.server))
        self.assertEqual(result, self.catalog_path.read_bytes())
        self.assertEqual(catalog.verified(self.catalog_path)[0], raw)
        self.assertFalse(any(c[0] in ("POST", "PUT", "DELETE") for c in self.server.calls))
        for invalid in (dict(plan, entries=[self.candidate]), dict(plan, removed_ids=["demo"]),
                        dict(plan, base_payload_sha256="sha256:" + "2" * 64)):
            factory = mock.Mock()
            with self.assertRaises(ValueError):
                publisher.unchanged_catalog(invalid, self.catalog_path, SHA, factory)
            factory.assert_not_called()

    def test_unchanged_catalog_writes_verified_payload_and_envelope(self):
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        raw, _ = self.write_signed(self.body)
        args = self.args(plan=str(self.directory / "plan.json"), output=str(self.directory / "result"), catalog=str(self.catalog_path))
        import json
        with open(args.plan, "w") as stream:
            json.dump(dict(self.plan, base_payload_sha256=oci.digest(raw), entries=[], catalog_update_required=False), stream)
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic-unused"), clear=True):
            publisher.catalog_phase(args, lambda path: oci.Registry(path, transport=self.server))
        self.assertEqual((self.directory / "result/catalog.json").read_bytes(), self.catalog_path.read_bytes())
        self.assertEqual((self.directory / "result/payload.json").read_bytes(), catalog.verified(self.catalog_path)[0])

    def test_same_version_manifest_change_auto_patches_from_published(self):
        # The tracked version is the minimum desired version: a manifest change at the same
        # source version is published as the next patch of the market version, never rejected.
        self.body["extensions"] = [copy.deepcopy(self.candidate)]
        self.assertEqual(publisher.desired_entries(self.body, "versions"), [])
        self.body["extensions"][0]["manifest"]["name"] = "Unversioned change"
        entries = publisher.desired_entries(self.body, "versions")
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0]["manifest"]["version"], "2.0.1")
        self.assertEqual(entries[0]["packages"], [])

    def test_lower_source_version_with_code_change_patches_published(self):
        # Market is ahead of the tracked manifest (an automatic patch already shipped): a source-tree
        # change bumps the market patch again from the published version, not from the source version.
        published = copy.deepcopy(self.candidate)
        published["manifest"]["version"] = "2.0.4"
        self.body["extensions"] = [published]
        self.body["generation"] = {"source_commit": "1" * 40}
        source = copy.deepcopy(self.candidate["manifest"])
        source["version"] = "2.0.0"
        with mock.patch.object(publisher.manifests, "packaged", return_value=source), \
             mock.patch.object(publisher.index, "publishable_changed_ids", return_value={"demo"}):
            entries = publisher.desired_entries(self.body, "versions", head_sha=SHA)
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0]["manifest"]["version"], "2.0.5")

    def test_lower_source_version_without_change_is_skipped(self):
        published = copy.deepcopy(self.candidate)
        published["manifest"]["version"] = "2.0.4"
        self.body["extensions"] = [published]
        self.body["generation"] = {"source_commit": "1" * 40}
        source = copy.deepcopy(self.candidate["manifest"])
        source["version"] = "2.0.0"
        with mock.patch.object(publisher.manifests, "packaged", return_value=source), \
             mock.patch.object(publisher.index, "publishable_changed_ids", return_value=set()):
            self.assertEqual(publisher.desired_entries(self.body, "versions", head_sha=SHA), [])

    def test_manual_minor_and_major_override_take_precedence_and_continue_patching(self):
        for source_version, published_version, expected in (
                ("0.2.0", "0.1.0", "0.2.0"), ("1.0.0", "0.9.9", "1.0.0")):
            with self.subTest(source=source_version):
                published = copy.deepcopy(self.candidate)
                published["manifest"]["version"] = published_version
                self.body["extensions"] = [published]
                source = copy.deepcopy(self.candidate["manifest"])
                source["version"] = source_version
                with mock.patch.object(publisher.manifests, "packaged", return_value=source):
                    entries = publisher.desired_entries(self.body, "versions")
                self.assertEqual(entries[0]["manifest"]["version"], expected)
                # Once the manual version is published, further changes auto-patch from it.
                self.body["extensions"] = [copy.deepcopy(entries[0])]
                self.body["extensions"][0]["packages"] = self.candidate["packages"]
                source = copy.deepcopy(self.candidate["manifest"])
                source["version"] = expected
                source["description"] = "code-only follow-up"
                with mock.patch.object(publisher.manifests, "packaged", return_value=source), \
                     mock.patch.object(publisher.index, "publishable_changed_ids", return_value={"demo"}):
                    followup = publisher.desired_entries(self.body, "versions", head_sha=SHA)
                major, minor, patch = map(int, expected.split("."))
                self.assertEqual(followup[0]["manifest"]["version"], f"{major}.{minor}.{patch + 1}")

    def test_tags_only_change_keeps_published_version_when_source_is_behind(self):
        published = copy.deepcopy(self.candidate)
        published["manifest"]["version"] = "2.0.4"
        published["tags"] = ["old"]
        self.body["extensions"] = [published]
        self.body["generation"] = {"source_commit": "1" * 40}
        source = copy.deepcopy(self.candidate["manifest"])
        source["version"] = "2.0.0"
        with mock.patch.object(publisher.manifests, "packaged", return_value=source), \
             mock.patch.object(publisher.manifests, "tags", return_value=["new"]), \
             mock.patch.object(publisher.index, "publishable_changed_ids", return_value=set()):
            entries = publisher.desired_entries(self.body, "versions", head_sha=SHA)
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0]["manifest"]["version"], "2.0.4")
        self.assertEqual(entries[0]["tags"], ["new"])
        self.assertEqual(entries[0]["packages"], published["packages"])

    def test_new_versions_cannot_publish_before_bootstrap_catalog(self):
        self.entry["packages"][0]["url"] = "release:demo-v1.2.3/demo-1.2.3.tar.gz"
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            publisher.desired_entries(self.body, "versions")

    def test_bootstrap_requires_all_fourteen_any_packages(self):
        with self.assertRaisesRegex(ValueError, "14"):
            publisher.desired_entries(self.body, "bootstrap")
        entries = []
        for i in range(14):
            entry = copy.deepcopy(self.entry)
            entry["manifest"]["id"] = "demo-" + str(i)
            entries.append(entry)
        body = dict(self.body, extensions=entries)
        self.assertEqual(len(publisher.desired_entries(body, "bootstrap")), 14)
        body["extensions"][0]["packages"][0]["platforms"] = ["linux-amd64"]
        with self.assertRaisesRegex(ValueError, "any"):
            publisher.desired_entries(body, "bootstrap")

    def test_artifact_run_provenance_fail_closed(self):
        run = {"repository": {"id": publisher.SOURCE_REPOSITORY_ID}, "head_sha": SHA, "head_branch": "main",
               "conclusion": None, "status": "in_progress", "path": publisher.PUBLISH_WORKFLOW, "event": "push"}
        jobs = {"total_count": 1, "jobs": [{"name": publisher.PACKAGES_JOB_NAME,
                                             "status": "completed", "conclusion": "success"}]}
        with mock.patch.object(publisher, "cutover_gate"):
            with mock.patch.object(publisher, "gh", side_effect=[catalog.encode(run), catalog.encode(jobs)]):
                publisher.validate_run(self.args())
            for change in ({"event": "pull_request"}, {"head_branch": "untrusted"},
                           {"head_sha": "2" * 40}, {"repository": {"id": 123}},
                           {"repository": {"id": publisher.DISTRIBUTION_REPOSITORY_ID}},
                           {"path": "other.yml"}):
                with mock.patch.object(publisher, "gh", return_value=catalog.encode(dict(run, **change))):
                    with self.assertRaises(ValueError):
                        publisher.validate_run(self.args())
            # A rerun may have completed packages successfully even though a later visibility gate failed.
            manual = dict(run, event="workflow_dispatch", conclusion="failure")
            with mock.patch.object(publisher, "gh", side_effect=[catalog.encode(manual), catalog.encode(jobs)]):
                publisher.validate_run(self.args())
            for bad_jobs in ({"total_count": 0, "jobs": []},
                             {"total_count": 1, "jobs": [{"name": "packages", "status": "completed", "conclusion": "success"}]},
                             {"total_count": 1, "jobs": [{"name": publisher.PACKAGES_JOB_NAME, "status": "completed", "conclusion": "failure"}]},
                             {"total_count": 1, "jobs": [{"name": publisher.PACKAGES_JOB_NAME, "status": "completed", "conclusion": "skipped"}]},
                             {"total_count": 1, "jobs": [{"name": publisher.PACKAGES_JOB_NAME, "status": "in_progress", "conclusion": None}]},
                             {"total_count": 101, "jobs": [jobs["jobs"][0]]}):
                with mock.patch.object(publisher, "gh", side_effect=[catalog.encode(manual), catalog.encode(bad_jobs)]):
                    with self.assertRaises(ValueError):
                        publisher.validate_run(self.args())

    def test_publisher_never_mutates_releases_or_git_history(self):
        root = pathlib.Path(__file__).resolve().parent.parent.parent
        publisher = "\n".join((root / p).read_text() for p in (
            "scripts/extensions/release.sh",
            "scripts/extensions/publish-oci.py",
            "scripts/extensions/index.py",
            "scripts/extensions/sign-index.py",
        ))
        for prohibited in ("gh release create", "gh release delete", "git tag ", "git push",
                           "git rebase", "::warning::no EXTENSION_MARKET_SIGNING_KEY"):
            self.assertNotIn(prohibited, publisher)
        self.assertNotIn("PERSONA_OCI_CUTOVER_READY", publisher)

        workflow = (root / ".github/workflows/extensions-publish.yml").read_text()
        for prohibited in ("gh release create", "gh release delete", "git tag ", "git rebase",
                           "PERSONA_OCI_CUTOVER_READY"):
            self.assertNotIn(prohibited, workflow)
        # The only push target is the separate signed-index distribution repository.
        self.assertIn("nwverse/persona-extensions.git", workflow)
        self.assertIn('git push origin "HEAD:main"', workflow)
        self.assertIn('branch="catalog/sync-', workflow)
        self.assertIn("verified-unsigned-payload", workflow)
        self.assertIn("signed-oci-catalog", workflow)

    def test_push_strips_registry_and_signing_secrets_from_package_subprocess(self):
        output = self.directory / "push-env"
        dist_dir = self.directory / "dist"
        dist_dir.mkdir()
        built = archive(self.candidate["manifest"])
        seen_env = {}
        real_run = publisher.subprocess.run

        def fake_run(cmd, *args, **kwargs):
            if cmd and str(cmd[0]).endswith("package.sh"):
                seen_env.update(kwargs.get("env") or {})
                (dist_dir / oci.filename("demo", "2.0.0")).write_bytes(built)
                return mock.Mock(returncode=0)
            return real_run(cmd, *args, **kwargs)

        args = self.args(mode="versions", output=str(output), catalog=str(self.catalog_path))
        env = isolated_environ(
            GHCR_TOKEN="synthetic-ghcr",
            EXTENSION_GHCR_TOKEN="synthetic-pat",
            GH_TOKEN="synthetic-gh",
            EXTENSION_MARKET_SIGNING_KEY="synthetic-key",
            GITHUB_ACTOR="synthetic-user",
        )
        server = fake_oci.FakeRegistry()
        real_registry = oci.Registry
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog, "ROOT", self.directory), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
             mock.patch.object(publisher.catalog_l10n, "catalog_diff_ids", return_value=[]), \
             mock.patch.object(publisher.subprocess, "run", side_effect=fake_run), \
             mock.patch.object(publisher.oci, "Registry",
                               side_effect=lambda path, token, username: real_registry(path, token, username, transport=server)), \
             mock.patch.dict(os.environ, env, clear=True):
            publisher.push(args)
        self.assertTrue(seen_env, "package.sh subprocess was not invoked")
        for secret_var in ("GHCR_TOKEN", "EXTENSION_GHCR_TOKEN", "GH_TOKEN", "EXTENSION_MARKET_SIGNING_KEY"):
            self.assertNotIn(secret_var, seen_env)
        self.assertEqual(seen_env.get("GITHUB_ACTOR"), "synthetic-user")

    def test_one_extension_failure_is_isolated_and_healthy_extensions_publish(self):
        server = fake_oci.FakeRegistry()
        good_manifest = {"manifest_version": 1, "id": "demo", "version": "1.0.0", "name": "Demo changed"}
        bad_manifest = {"manifest_version": 1, "id": "other", "version": "2.0.0", "name": "Other changed"}
        source_manifests = {"demo": good_manifest, "other": bad_manifest}

        def package_for(manifest):
            data = archive(manifest)
            encoded = oci.manifest_bytes(oci.manifest(
                manifest["id"], manifest["version"], oci.digest(data), len(data)))
            ref = oci.digest(encoded)
            server.blobs.update({oci.digest(data): data, oci.digest(oci.EMPTY_CONFIG): oci.EMPTY_CONFIG})
            server.manifests.update({manifest["version"]: encoded, ref: encoded})
            return data, ref, {"url": oci.package_url(manifest["id"], ref),
                               "sha256": oci.digest(data)[7:], "size": len(data)}

        old_demo = dict(self.entry["manifest"], id="demo", version="1.0.0", name="Demo")
        old_other = dict(self.entry["manifest"], id="other", version="2.0.0", name="Other")
        old_demo_data, _, demo_package = package_for(old_demo)
        old_other_data, _, other_package = package_for(old_other)
        self.body["extensions"] = [
            {"manifest": old_demo, "tags": ["synthetic"], "packages": [demo_package]},
            {"manifest": old_other, "tags": ["synthetic"], "packages": [other_package]},
        ]
        self.body["generation"] = {
            "repository": publisher.SOURCE_REPOSITORY,
            "repository_id": publisher.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": "sha256:" + "0" * 64,
            "source_commit": "1" * 40,
            "source_inventory_hash": "sha256:" + "0" * 64,
            "mode": "versions",
        }
        raw, _ = self.write_signed(self.body)
        output = self.directory / "isolated-push"
        dist_dir = self.directory / "dist"
        dist_dir.mkdir()
        args = self.args(mode="versions", output=str(output), catalog=str(self.catalog_path))
        env = isolated_environ(GHCR_TOKEN="synthetic-token", GITHUB_ACTOR="synthetic-user")

        real_run = publisher.subprocess.run

        def fake_run(cmd, *args, **kwargs):
            if cmd and str(cmd[0]).endswith("package.sh"):
                extension_id = cmd[1]
                if extension_id == "other":
                    raise subprocess.CalledProcessError(1, cmd)
                manifest = dict(source_manifests[extension_id], version="1.0.1")
                (dist_dir / oci.filename(extension_id, "1.0.1")).write_bytes(archive(manifest))
                return mock.Mock(returncode=0)
            return real_run(cmd, *args, **kwargs)

        real_registry = oci.Registry
        with mock.patch.object(publisher, "cutover_gate"), \
             mock.patch.object(publisher.catalog, "ROOT", self.directory), \
             mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
             mock.patch.object(publisher.catalog_l10n, "catalog_diff_ids", return_value=[]), \
             mock.patch.object(publisher.manifests, "ids", return_value=["demo", "other"]), \
             mock.patch.object(publisher.manifests, "packaged",
                               side_effect=lambda eid: source_manifests[eid]), \
             mock.patch.object(publisher.subprocess, "run", side_effect=fake_run), \
             mock.patch.object(publisher.oci, "Registry",
                               side_effect=lambda path, token, username:
                               real_registry(path, token, username, transport=server)), \
             mock.patch.dict(os.environ, env, clear=True):
            publisher.push(args)
        plan = catalog.loads((output / "plan.json").read_bytes())
        self.assertEqual([e["manifest"]["id"] for e in plan["entries"]], ["demo"])
        self.assertEqual(plan["entries"][0]["manifest"]["version"], "1.0.1")
        self.assertEqual(len(plan["failed_extensions"]), 1)
        failure = plan["failed_extensions"][0]
        self.assertEqual(failure["id"], "other")
        self.assertEqual(failure["stage"], "package")
        self.assertIn("external operation failed", failure["error"])
        self.assertTrue(plan["catalog_update_required"])

        # The catalog phase recomputes the same plan and still signs/verifies the healthy extension;
        # the failed one keeps its prior published entry.
        factory = lambda path: oci.Registry(path, transport=server)
        with mock.patch.object(publisher.manifests, "ids", return_value=["demo", "other"]), \
             mock.patch.object(publisher.manifests, "packaged",
                               side_effect=lambda eid: source_manifests[eid]):
            entries = publisher.validate_plan(plan, raw, self.body, SHA)
            self.assertEqual([e["manifest"]["id"] for e in entries], ["demo"])
            payload = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA, factory))
        self.assertEqual([e["manifest"]["id"] for e in payload["extensions"]], ["demo", "other"])
        self.assertEqual(payload["extensions"][0]["manifest"]["version"], "1.0.1")
        self.assertEqual(payload["extensions"][1]["manifest"]["version"], "2.0.0")

        summary = self.directory / "step-summary.md"
        with mock.patch.dict(os.environ, {"GITHUB_STEP_SUMMARY": str(summary)}, clear=False):
            self.assertEqual(publisher.report_failures(output / "plan.json", fail=False), 0)
            self.assertEqual(publisher.report_failures(output / "plan.json", fail=True), 1)
        text = summary.read_text()
        self.assertIn("other", text)
        self.assertIn("package", text)

    def test_validation_failure_is_isolated_before_packaging(self):
        good = {"manifest_version": 1, "id": "demo", "version": "1.0.0", "name": "Demo"}
        invalid = {"manifest_version": 1, "id": "other", "version": "not-semver", "name": "Other"}
        self.body["extensions"] = []
        with mock.patch.object(publisher.manifests, "ids", return_value=["demo", "other"]), \
             mock.patch.object(publisher.manifests, "packaged",
                               side_effect=lambda eid: good if eid == "demo" else invalid):
            entries, failures = publisher.resolve_plan(self.body, "versions", SHA)
        self.assertEqual([e["manifest"]["id"] for e in entries], ["demo"])
        self.assertEqual([f["id"] for f in failures], ["other"])
        self.assertEqual(failures[0]["stage"], "validate")

    def test_report_without_plan_is_non_fatal(self):
        self.assertEqual(publisher.report_failures(self.directory / "missing.json", fail=True), 0)

    def _build_multi_extension_fixture(self, specs):
        """Create signed catalog, source mocks, and plan for multiple extensions.

        `specs` is a list of `(extension_id, old_version, new_version)` tuples; when `new_version`
        is None the extension is unchanged in the plan.
        """
        servers = {}
        catalog_entries = []
        plan_entries = []
        source_manifests = {}
        tags_map = {}
        for extension_id, old_version, new_version in specs:
            server = fake_oci.FakeRegistry()
            servers[extension_id] = server

            def register(manifest, srv=server):
                data = archive(manifest)
                encoded = oci.manifest_bytes(oci.manifest(
                    manifest["id"], manifest["version"], oci.digest(data), len(data)))
                ref = oci.digest(encoded)
                srv.blobs.update({oci.digest(data): data, oci.digest(oci.EMPTY_CONFIG): oci.EMPTY_CONFIG})
                srv.manifests.update({manifest["version"]: encoded, ref: encoded})
                return {"url": oci.package_url(manifest["id"], ref),
                        "sha256": oci.digest(data)[7:], "size": len(data)}

            old_manifest = dict(self.entry["manifest"], id=extension_id, version=old_version,
                                name=extension_id.title())
            old_pkg = register(old_manifest)
            old_entry = {"manifest": old_manifest, "tags": ["synthetic"], "packages": [old_pkg]}
            catalog_entries.append(old_entry)
            tags_map[extension_id] = ["synthetic"]
            if new_version is not None:
                new_manifest = dict(old_manifest, version=new_version)
                new_pkg = register(new_manifest)
                plan_entries.append({"manifest": new_manifest, "tags": ["synthetic"], "packages": [new_pkg]})
                source_manifests[extension_id] = new_manifest
            else:
                source_manifests[extension_id] = old_manifest

        body = copy.deepcopy(self.body)
        body["extensions"] = catalog_entries
        raw, _ = self.write_signed(body)
        plan = {
            "repository_id": publisher.SOURCE_REPOSITORY_ID,
            "head_sha": SHA,
            "mode": "versions",
            "base_payload_sha256": oci.digest(raw),
            "entries": plan_entries,
            "release_receipts": [],
            "removed_ids": [],
            "catalog_update_required": bool(plan_entries),
        }
        return servers, plan, source_manifests, tags_map

    def test_generate_payload_single_failure_reraises_original_exception_unchanged(self):
        for case, setup, expected_type, expected_message in (
            ("private-403", lambda srv: setattr(srv, "failure", 403), ValueError,
             "OCI GET failed (HTTP 403: package may be private or not yet public)"),
            ("missing-404", lambda srv: srv.manifests.clear(), oci.Missing,
             "OCI resource not found"),
            ("bad-archive", lambda srv: None, ValueError,
             "archive is missing a regular platform binary"),
        ):
            with self.subTest(case=case):
                servers, plan, source_manifests, tags_map = self._build_multi_extension_fixture([
                    ("demo", "1.0.0", "1.1.0"),
                    ("other", "1.0.0", "1.1.0"),
                ])
                if case == "bad-archive":
                    bad_manifest = dict(source_manifests["other"],
                                        runtime={"command": {"linux-amd64": "bin/other"}})
                    data = archive(bad_manifest)
                    encoded = oci.manifest_bytes(oci.manifest(
                        "other", "1.1.0", oci.digest(data), len(data)))
                    ref = oci.digest(encoded)
                    servers["other"].blobs[oci.digest(data)] = data
                    servers["other"].manifests[ref] = encoded
                    source_manifests["other"] = bad_manifest
                    plan["entries"][1]["manifest"] = bad_manifest
                    plan["entries"][1]["packages"] = [{
                        "url": oci.package_url("other", ref),
                        "sha256": oci.digest(data)[7:], "size": len(data),
                    }]
                else:
                    setup(servers["other"])

                def factory(path):
                    ext_id = path.removeprefix(oci.PREFIX)
                    return oci.Registry(path, transport=servers[ext_id])

                with mock.patch.object(publisher.manifests, "ids", return_value=["demo", "other"]), \
                     mock.patch.object(publisher.manifests, "packaged",
                                       side_effect=lambda eid: source_manifests[eid]), \
                     mock.patch.object(publisher.manifests, "tags",
                                       side_effect=lambda eid: tags_map[eid]):
                    with self.assertRaises(expected_type) as caught:
                        publisher.generate_payload(plan, self.catalog_path, SHA, factory)
                self.assertEqual(str(caught.exception), expected_message)
                self.assertNotIn("anonymous OCI verification failed for", str(caught.exception))

    def test_generate_payload_aggregates_multiple_failures_in_sorted_order(self):
        servers, plan, source_manifests, tags_map = self._build_multi_extension_fixture([
            ("alpha", "1.0.0", "1.1.0"),
            ("beta", "1.0.0", "1.1.0"),
            ("gamma", "1.0.0", "1.1.0"),
            ("zeta", "1.0.0", "1.1.0"),
        ])
        # alpha: missing platform binary in archive.
        bad_alpha = dict(source_manifests["alpha"], runtime={"command": {"linux-amd64": "bin/alpha"}})
        alpha_data = archive(bad_alpha)
        alpha_encoded = oci.manifest_bytes(oci.manifest(
            "alpha", "1.1.0", oci.digest(alpha_data), len(alpha_data)))
        alpha_ref = oci.digest(alpha_encoded)
        servers["alpha"].blobs[oci.digest(alpha_data)] = alpha_data
        servers["alpha"].manifests[alpha_ref] = alpha_encoded
        source_manifests["alpha"] = bad_alpha
        plan["entries"][0]["manifest"] = bad_alpha
        plan["entries"][0]["packages"] = [{
            "url": oci.package_url("alpha", alpha_ref),
            "sha256": oci.digest(alpha_data)[7:], "size": len(alpha_data),
        }]
        # gamma: missing OCI manifest (404 -> oci.Missing).
        servers["gamma"].manifests.clear()
        # zeta: private package (403).
        servers["zeta"].failure = 403

        # Downloads ordering puts zeta first and alpha last; failures must still aggregate sorted by id.
        metadata = {
            "downloads_updated_at": "2026-01-02T03:04:05Z",
            "downloads": {"zeta": 400, "gamma": 300, "beta": 200, "alpha": 100},
        }
        visited = []

        def factory(path):
            ext_id = path.removeprefix(oci.PREFIX)
            visited.append(ext_id)
            return oci.Registry(path, transport=servers[ext_id])

        with mock.patch.object(publisher.manifests, "ids",
                               return_value=["alpha", "beta", "gamma", "zeta"]), \
             mock.patch.object(publisher.manifests, "packaged",
                               side_effect=lambda eid: source_manifests[eid]), \
             mock.patch.object(publisher.manifests, "tags",
                               side_effect=lambda eid: tags_map[eid]):
            with self.assertRaises(ValueError) as caught:
                publisher.generate_payload(plan, self.catalog_path, SHA, factory, metadata=metadata)
        # Every extension is checked despite zeta failing first.
        self.assertEqual(visited, ["zeta", "gamma", "beta", "alpha"])
        self.assertEqual(
            str(caught.exception),
            "anonymous OCI verification failed for 3 extensions: "
            "alpha (archive is missing a regular platform binary); "
            "gamma (OCI resource not found); "
            "zeta (OCI GET failed (HTTP 403: package may be private or not yet public))",
        )
        self.assertNotIn("beta", str(caught.exception))

    def test_verify_catalog_packages_multi_platform_and_multi_release_report_once_per_extension(self):
        # Multi-platform private package fails on its first platform without duplicate reports or extra requests.
        alpha_server = fake_oci.FakeRegistry()
        alpha_manifest = dict(self.entry["manifest"], id="alpha", version="1.0.0", name="Alpha",
                              runtime={"command": {"linux-amd64": "bin/linux", "darwin-arm64": "bin/mac"}})
        alpha_packages = []
        for platform, path in alpha_manifest["runtime"]["command"].items():
            data = archive(alpha_manifest, [(path, b"bin", 0o755)])
            encoded = oci.manifest_bytes(oci.manifest("alpha", "1.0.0", oci.digest(data), len(data), platform))
            ref = oci.digest(encoded)
            alpha_packages.append({"url": oci.package_url("alpha", ref),
                                   "sha256": oci.digest(data)[7:], "size": len(data),
                                   "platforms": [platform]})
        alpha_server.failure = 403
        alpha_entry = {"manifest": alpha_manifest, "tags": [], "packages": alpha_packages}

        # Multi-release extension: historical baseline succeeds, newer release archive fails.
        beta_server = fake_oci.FakeRegistry()
        beta_old = dict(self.entry["manifest"], id="beta", version="1.0.0", name="Beta")
        beta_old_data = archive(beta_old)
        beta_old_encoded = oci.manifest_bytes(oci.manifest("beta", "1.0.0", oci.digest(beta_old_data), len(beta_old_data)))
        beta_old_ref = oci.digest(beta_old_encoded)
        beta_server.blobs.update({oci.digest(beta_old_data): beta_old_data,
                                  oci.digest(oci.EMPTY_CONFIG): oci.EMPTY_CONFIG})
        beta_server.manifests[beta_old_ref] = beta_old_encoded
        beta_new = dict(self.entry["manifest"], id="beta", version="2.0.0", name="Beta",
                        runtime={"command": {"linux-amd64": "bin/beta"}})
        beta_new_data = archive(beta_new)
        beta_new_encoded = oci.manifest_bytes(oci.manifest("beta", "2.0.0", oci.digest(beta_new_data), len(beta_new_data)))
        beta_new_ref = oci.digest(beta_new_encoded)
        beta_server.blobs[oci.digest(beta_new_data)] = beta_new_data
        beta_server.manifests[beta_new_ref] = beta_new_encoded
        beta_entry = {
            "manifest": beta_old,
            "tags": [],
            "packages": [{"url": oci.package_url("beta", beta_old_ref),
                          "sha256": oci.digest(beta_old_data)[7:], "size": len(beta_old_data)}],
            "releases": [{
                "manifest": beta_new,
                "packages": [{"url": oci.package_url("beta", beta_new_ref),
                              "sha256": oci.digest(beta_new_data)[7:], "size": len(beta_new_data)}],
            }],
        }

        servers = {"alpha": alpha_server, "beta": beta_server}
        factory = lambda path: oci.Registry(path, transport=servers[path.removeprefix(oci.PREFIX)])
        with self.assertRaises(ValueError) as caught:
            publisher.verify_catalog_packages([beta_entry, alpha_entry], factory)
        self.assertEqual(
            str(caught.exception),
            "anonymous OCI verification failed for 2 extensions: "
            "alpha (OCI GET failed (HTTP 403: package may be private or not yet public)); "
            "beta (archive is missing a regular platform binary)",
        )
        # alpha stopped on its first platform after 403 instead of hammering the second platform.
        manifest_calls = [c for c in alpha_server.calls if "/manifests/" in c[1]]
        self.assertEqual(len(manifest_calls), 1)

    def test_unchanged_catalog_aggregates_multiple_failures_and_preserves_single_failure(self):
        servers, plan, source_manifests, tags_map = self._build_multi_extension_fixture([
            ("zeta", "1.0.0", None),
            ("beta", "1.0.0", None),
            ("alpha", "1.0.0", None),
        ])
        factory = lambda path: oci.Registry(path, transport=servers[path.removeprefix(oci.PREFIX)])
        with mock.patch.object(publisher.manifests, "ids", return_value=["alpha", "beta", "zeta"]), \
             mock.patch.object(publisher.manifests, "packaged",
                               side_effect=lambda eid: source_manifests[eid]), \
             mock.patch.object(publisher.manifests, "tags",
                               side_effect=lambda eid: tags_map[eid]):
            # Single failure re-raises verbatim.
            servers["zeta"].failure = 401
            with self.assertRaises(ValueError) as single:
                publisher.unchanged_catalog(plan, self.catalog_path, SHA, factory)
            self.assertEqual(
                str(single.exception),
                "OCI GET failed (HTTP 401: package may be private or not yet public)",
            )
            # Multiple failures aggregate in sorted extension_id order regardless of catalog order.
            servers["alpha"].failure = 403
            visited = []

            def tracking_factory(path):
                ext_id = path.removeprefix(oci.PREFIX)
                visited.append(ext_id)
                return oci.Registry(path, transport=servers[ext_id])

            with self.assertRaises(ValueError) as multi:
                publisher.unchanged_catalog(plan, self.catalog_path, SHA, tracking_factory)
            self.assertEqual(visited, ["zeta", "beta", "alpha"])
            self.assertEqual(
                str(multi.exception),
                "anonymous OCI verification failed for 2 extensions: "
                "alpha (OCI GET failed (HTTP 403: package may be private or not yet public)); "
                "zeta (OCI GET failed (HTTP 401: package may be private or not yet public))",
            )


MINIMAL_MANIFEST = {"manifest_version": 1, "id": "demo", "version": "1.2.3", "name": "Demo"}


def raw_tar_gz(entries):
    """Build a gzip tar with arbitrary member names (the shared archive() helper always prefixes the id)."""
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w:gz") as archive:
        for name, payload in entries:
            info = tarfile.TarInfo(name)
            info.size, info.mode = len(payload), 0o644
            archive.addfile(info, io.BytesIO(payload))
    return output.getvalue()


class ScanBudgetTests(unittest.TestCase):
    class _EndOfStream:
        def __init__(self, requests):
            self.requests = requests

        def read(self, size=-1):
            self.requests.append(size)
            return b""

    class _FixedChunks:
        def __init__(self):
            self.requests = []

        def read(self, size=-1):
            self.requests.append(size)
            return b"x" * size

    def test_missing_negative_and_none_sizes_are_bounded(self):
        requests = []
        budget = publisher.ScanBudget(self._EndOfStream(requests))
        for read in (budget.read, lambda: budget.read(-1), lambda: budget.read(None)):
            requests.clear()
            self.assertEqual(read(), b"")
            # The underlying stream must never receive the negative/None "read to EOF" sentinel.
            self.assertEqual(requests, [publisher.MAX_TAR_BYTES + 1])
            self.assertIsInstance(requests[0], int)
            self.assertGreater(requests[0], 0)

    def test_cumulative_reads_stop_at_the_budget_plus_one_byte(self):
        stream = self._FixedChunks()
        with mock.patch.object(publisher, "MAX_TAR_BYTES", 10):
            budget = publisher.ScanBudget(stream)
            self.assertEqual(budget.read(4), b"x" * 4)
            self.assertEqual(budget.read(4), b"x" * 4)
            self.assertEqual(budget.read(2), b"x" * 2)
            self.assertEqual(budget.left, 0)
            # The next call is allowed one byte beyond the budget so overflow is detected.
            with self.assertRaisesRegex(ValueError, "decompressed scan budget"):
                budget.read(1)
            self.assertEqual(stream.requests[-1], 1)

        # Near the limit, a sentinel read asks only for the remaining bytes plus one; that over-read
        # is the single sentinel byte and it trips the budget error.
        stream = self._FixedChunks()
        with mock.patch.object(publisher, "MAX_TAR_BYTES", 10):
            budget = publisher.ScanBudget(stream)
            budget.read(7)
            with self.assertRaisesRegex(ValueError, "decompressed scan budget"):
                budget.read(-1)
            self.assertEqual(stream.requests[-1], 4)

    def test_oversized_positive_read_is_capped_then_detected(self):
        stream = self._FixedChunks()
        with mock.patch.object(publisher, "MAX_TAR_BYTES", 10):
            budget = publisher.ScanBudget(stream)
            budget.read(9)
            with self.assertRaisesRegex(ValueError, "decompressed scan budget"):
                budget.read(100)
            # Only the remaining one byte plus the overflow sentinel is requested, never 100.
            self.assertEqual(stream.requests[-1], 2)


class ScanArchiveInputTests(unittest.TestCase):
    def test_non_bytes_input_is_rejected_before_touching_length(self):
        for value in (None, "", "demo", 123, ["demo"], {"id": "demo"}, memoryview(b"demo")):
            with self.subTest(value=repr(value)), \
                    self.assertRaisesRegex(ValueError, "archive input must be bytes"):
                publisher.scan_archive(value, "demo")

    def test_bytearray_is_accepted_like_bytes(self):
        data = archive(MINIMAL_MANIFEST)
        manifest, _, saved = publisher.scan_archive(bytearray(data), "demo")
        self.assertEqual(manifest["id"], "demo")
        self.assertIn("persona-extension.json", saved)

    def test_extractfile_returning_none_fails_closed(self):
        data = archive(MINIMAL_MANIFEST)
        with mock.patch.object(tarfile.TarFile, "extractfile", return_value=None), \
                self.assertRaisesRegex(ValueError, "could not be extracted"):
            publisher.scan_archive(data, "demo")

    def test_member_read_length_mismatch_fails_closed(self):
        data = archive(MINIMAL_MANIFEST)

        class ShortMember:
            def read(self, size=-1):
                return b"short"

        class LongMember:
            def read(self, size=-1):
                return b"x" * (size + 1)

        for replacement, label in ((ShortMember(), "truncated"), (LongMember(), "overlong")):
            with self.subTest(label=label), \
                    mock.patch.object(tarfile.TarFile, "extractfile", return_value=replacement), \
                    self.assertRaisesRegex(ValueError, "size mismatch or truncated"):
                publisher.scan_archive(data, "demo")

    def test_truncated_gzip_archive_fails_closed(self):
        data = archive(MINIMAL_MANIFEST)
        with self.assertRaises(ValueError):
            publisher.scan_archive(data[: max(1, len(data) // 2)], "demo")

    def test_repeated_dot_segments_control_and_backslash_paths_are_rejected(self):
        payload = catalog.encode(MINIMAL_MANIFEST)
        bad_names = (
            "././demo/persona-extension.json",
            "demo/./persona-extension.json",
            "demo/../persona-extension.json",
            "../demo/persona-extension.json",
            "/demo/persona-extension.json",
            "demo\\persona-extension.json",
            "demo/x\x01y/persona-extension.json",
        )
        for name in bad_names:
            with self.subTest(name=name), \
                    self.assertRaisesRegex(ValueError, "unsafe path"):
                publisher.scan_archive(raw_tar_gz([(name, payload)]), "demo")

    def test_single_leading_dot_slash_prefix_remains_supported(self):
        data = raw_tar_gz([("./demo/persona-extension.json", catalog.encode(MINIMAL_MANIFEST))])
        manifest, _, saved = publisher.scan_archive(data, "demo")
        self.assertEqual(manifest["id"], "demo")
        self.assertIn("persona-extension.json", saved)


class GitHubReadFailureTests(unittest.TestCase):
    def test_missing_binary_fails_closed_without_diagnostic(self):
        diagnostic = "gh executable not found: synthetic-secret-token"
        with mock.patch.object(publisher.subprocess, "run",
                               side_effect=FileNotFoundError(diagnostic)):
            with self.assertRaises(ValueError) as caught:
                publisher.gh("api", "repos/nwverse/persona")
        self.assertEqual(str(caught.exception), "GitHub read operation failed: api")
        self.assertNotIn("synthetic-secret-token", str(caught.exception))

    def test_timeout_fails_closed(self):
        timeout = subprocess.TimeoutExpired(["gh", "api"], 180)
        with mock.patch.object(publisher.subprocess, "run", side_effect=timeout):
            with self.assertRaises(ValueError) as caught:
                publisher.gh("api", "repos/nwverse/persona")
        self.assertEqual(str(caught.exception), "GitHub read operation failed: api")

    def test_nonzero_exit_fails_closed_without_stderr(self):
        result = mock.Mock(returncode=1, stdout=b"", stderr=b"token=synthetic-secret")
        with mock.patch.object(publisher.subprocess, "run", return_value=result):
            with self.assertRaises(ValueError) as caught:
                publisher.gh("api", "repos/nwverse/persona")
        self.assertEqual(str(caught.exception), "GitHub read operation failed: api")
        self.assertNotIn("synthetic-secret", str(caught.exception))

    def test_successful_read_returns_stdout(self):
        result = mock.Mock(returncode=0, stdout=b'{"ok": true}')
        with mock.patch.object(publisher.subprocess, "run", return_value=result):
            self.assertEqual(publisher.gh("api", "repos/nwverse/persona"), b'{"ok": true}')


class IdentityBoundaryTests(unittest.TestCase):
    def test_accepts_integer_and_pure_digit_string_id(self):
        repository = publisher.SOURCE_REPOSITORY
        repository_id = publisher.SOURCE_REPOSITORY_ID
        for value in (repository_id, str(repository_id)):
            with self.subTest(value=repr(value)):
                publisher.identity(repository, value, "refs/heads/main")

    def test_rejects_bool_repository_id(self):
        for value in (True, False):
            with self.subTest(value=value), \
                    self.assertRaisesRegex(ValueError, "monorepo identity"):
                publisher.identity(publisher.SOURCE_REPOSITORY, value, "refs/heads/main")

    def test_rejects_none_and_non_integer_id_shapes(self):
        for value in (None, 123, float(publisher.SOURCE_REPOSITORY_ID), "123", "abc",
                      "", " " + str(publisher.SOURCE_REPOSITORY_ID),
                      str(publisher.SOURCE_REPOSITORY_ID) + " "):
            with self.subTest(value=repr(value)), \
                    self.assertRaisesRegex(ValueError, "monorepo identity"):
                publisher.identity(publisher.SOURCE_REPOSITORY, value, "refs/heads/main")

    def test_rejects_non_string_or_wrong_repository(self):
        for repository in (None, 123, ["nwverse/persona"], "nwverse/persona-extensions"):
            with self.subTest(repository=repr(repository)), \
                    self.assertRaisesRegex(ValueError, "monorepo identity"):
                publisher.identity(repository, publisher.SOURCE_REPOSITORY_ID, "refs/heads/main")

    def test_rejects_non_string_or_untrusted_ref(self):
        for ref in (None, 123, "main", "refs/tags/main", "refs/heads/other"):
            with self.subTest(ref=repr(ref)), \
                    self.assertRaisesRegex(ValueError, "trusted main"):
                publisher.identity(publisher.SOURCE_REPOSITORY,
                                   publisher.SOURCE_REPOSITORY_ID, ref)


class ToolchainHardeningRegressionTests(CatalogFixture, unittest.TestCase):
    def test_deno_source_bundle_above_manifest_limit_passes_and_over_bundle_limit_fails_cleanly(self):
        import hashlib
        large_bundle = b"export const value = 1;\n" + b"a" * (publisher.MANIFEST_MOST + 1024)
        digest = hashlib.sha256(large_bundle).hexdigest()
        manifest = {
            "manifest_version": 1,
            "id": "demo",
            "version": "1.0.0",
            "name": "Demo",
            "runtime": {
                "mode": "deno",
                "rpc": "stdio",
                "source": {"entry": "src/index.ts", "bundle": "build/demo.mjs", "sha256": digest},
            },
        }
        data = archive(manifest, [("build/demo.mjs", large_bundle, 0o644)])
        self.assertEqual(publisher.check_archive(data, manifest, strict=True), [])

        with mock.patch.object(publisher, "SOURCE_BUNDLE_MOST", len(large_bundle) - 1):
            with self.assertRaisesRegex(ValueError, "exceeds size limit"):
                publisher.check_archive(data, manifest, strict=True)

        bad_runtime = dict(manifest, runtime={"mode": "deno", "rpc": "stdio", "source": None})
        with self.assertRaisesRegex(ValueError, "source runtime is incomplete"):
            publisher.check_archive(archive(bad_runtime), bad_runtime)

    def test_trailing_slash_on_regular_file_and_divergent_legacy_manifest_are_rejected(self):
        payload = catalog.encode(MINIMAL_MANIFEST)
        with self.assertRaisesRegex(ValueError, "unsafe path"):
            publisher.scan_archive(raw_tar_gz([("demo/persona-extension.json/", payload)]), "demo")

        tampered_legacy = catalog.encode(dict(MINIMAL_MANIFEST, version="9.9.9"))
        data = archive(MINIMAL_MANIFEST, [("persona-plugin.json", tampered_legacy, 0o644)])
        with self.assertRaisesRegex(ValueError, "legacy manifest differs"):
            publisher.check_archive(data, MINIMAL_MANIFEST)

        matching_data = archive(MINIMAL_MANIFEST, [("persona-plugin.json", payload, 0o644)])
        self.assertEqual(publisher.check_archive(matching_data, MINIMAL_MANIFEST), [])

    def test_auto_patched_fallback_extension_remains_valid_when_unchanged(self):
        baseline_manifest = {
            "manifest_version": 1,
            "id": "demo",
            "version": "1.0.0",
            "name": "Demo",
            "engines": {"persona": ">=202611230000"},
        }
        patched_manifest = {
            "manifest_version": 1,
            "id": "demo",
            "version": "1.0.1",
            "name": "Demo",
            "engines": {"persona": ">=202612141557"},
            "permissions": {"secrets": {"keys": ["example"]}},
        }
        source_manifest = dict(patched_manifest, version="1.0.0")
        prior_entry = {
            "manifest": baseline_manifest,
            "packages": self.entry["packages"],
            "releases": [{"manifest": patched_manifest, "packages": self.entry["packages"]}],
            "tags": [],
        }
        body = dict(self.body, extensions=[prior_entry])
        with mock.patch.object(publisher, "source_inventory",
                               return_value=[{"manifest": source_manifest, "tags": []}]), \
                mock.patch.object(publisher, "change_ids_for", return_value=set()):
            entries, failures = publisher.resolve_plan(body, "versions", SHA)
        self.assertEqual(entries, [])
        self.assertEqual(failures, [])

    def test_deferred_extension_with_changed_source_icon_preserves_isolation_and_signed_icon_url(self):
        icon_tests = load("test_icons", "test-icons.py")
        old_icon = icon_tests.png(256, 256)
        new_icon = icon_tests.png(512, 512)
        old_sha = "2" * 40
        new_sha = "3" * 40
        server = fake_oci.FakeRegistry()

        def pkg_for(manifest_obj, icon_bytes):
            blob = archive(manifest_obj, [("assets/icon.png", icon_bytes, 0o644)])
            client = oci.Registry(oci.repository(manifest_obj["id"]), "synthetic", "synthetic", transport=server)
            ref = client.push_once(manifest_obj["id"], manifest_obj["version"], blob)
            return {"url": oci.package_url(manifest_obj["id"], ref),
                    "sha256": oci.digest(blob)[7:], "size": len(blob)}

        demo_manifest = {"manifest_version": 1, "id": "demo", "version": "1.0.0", "name": "Demo"}
        other_manifest = {"manifest_version": 1, "id": "other", "version": "2.0.0", "name": "Other"}
        other_next = dict(other_manifest, version="2.0.1")

        demo_prior = {
            "manifest": demo_manifest,
            "packages": [pkg_for(demo_manifest, old_icon)],
            "tags": [],
            "icon": "assets/icon.png",
            "icon_url": catalog.icon_url("demo", "assets/icon.png", old_sha),
        }
        other_prior = {
            "manifest": other_manifest,
            "packages": [pkg_for(other_manifest, old_icon)],
            "tags": [],
            "icon": "assets/icon.png",
            "icon_url": catalog.icon_url("other", "assets/icon.png", old_sha),
        }
        body = {
            "market_version": 1,
            "signing_key": self.public,
            "extensions": [demo_prior, other_prior],
            "generation": {
                "repository": catalog.SOURCE_REPOSITORY,
                "repository_id": catalog.SOURCE_REPOSITORY_ID,
                "base_catalog_hash": "sha256:" + "0" * 64,
                "source_commit": old_sha,
                "source_inventory_hash": "sha256:" + "1" * 64,
                "mode": "versions",
            },
        }
        raw, _ = self.write_signed(body)

        # Write changed source icons into the temporary repo root: demo's icon was replaced,
        # other's icon matches its newly built package.
        (self.directory / "extensions/demo/assets").mkdir(parents=True)
        (self.directory / "extensions/demo/assets/icon.png").write_bytes(new_icon)
        (self.directory / "extensions/other/assets").mkdir(parents=True)
        (self.directory / "extensions/other/assets/icon.png").write_bytes(new_icon)

        other_new_pkg = pkg_for(other_next, new_icon)
        plan = {
            "repository_id": publisher.SOURCE_REPOSITORY_ID,
            "head_sha": new_sha,
            "mode": "versions",
            "base_payload_sha256": oci.digest(raw),
            "entries": [{
                "manifest": other_next,
                "tags": [],
                "icon": "assets/icon.png",
                "packages": [other_new_pkg],
            }],
            "release_receipts": [],
            "removed_ids": [],
            "failed_extensions": [{"id": "demo", "stage": "package", "error": "build failed"}],
            "catalog_update_required": True,
        }
        inventory = [
            {"manifest": demo_manifest, "tags": [], "icon": "assets/icon.png"},
            {"manifest": other_next, "tags": [], "icon": "assets/icon.png"},
        ]
        with mock.patch.object(catalog, "ROOT", self.directory), \
                mock.patch.object(publisher, "source_inventory", return_value=inventory), \
                mock.patch.object(publisher.manifests, "ids", return_value=["demo", "other"]), \
                mock.patch.object(publisher, "change_ids_for", return_value={"demo", "other"}), \
                mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                mock.patch.object(publisher.catalog_l10n, "catalog_diff_ids", return_value=[]):
            payload = publisher.generate_payload(
                plan, self.catalog_path, new_sha,
                lambda p: oci.Registry(p, transport=server),
            )
        generated = catalog.loads(payload)
        by_id = {e["manifest"]["id"]: e for e in generated["extensions"]}
        self.assertEqual(by_id["demo"]["icon_url"], demo_prior["icon_url"])
        self.assertEqual(by_id["other"]["icon_url"], catalog.icon_url("other", "assets/icon.png", new_sha))
        self.assertEqual(generated["generation"]["deferred_extensions"], {"demo": old_sha})

    def test_report_failures_sanitizes_newlines_in_workflow_commands(self):
        plan_path = self.directory / "plan.json"
        plan_path.write_bytes(catalog.encode({
            "failed_extensions": [{
                "id": "demo",
                "stage": "package",
                "error": "build failed\n::add-mask::secret\r::error::injected",
            }],
        }))
        stream = io.StringIO()
        with mock.patch.object(sys, "stdout", stream), \
                mock.patch.dict(os.environ, isolated_environ(), clear=True):
            rc = publisher.report_failures(plan_path, fail=True)
        self.assertEqual(rc, 1)
        lines = stream.getvalue().splitlines()
        command_lines = [line for line in lines if line.startswith("::")]
        self.assertEqual(len(command_lines), 1)
        self.assertTrue(command_lines[0].startswith("::error::[package] demo: "))

    def test_write_bytes_atomic_preserves_existing_file_and_cleans_temp_on_failure(self):
        target = self.directory / "plan.json"
        target.write_bytes(b"original")
        with mock.patch.object(publisher.os, "replace", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                publisher._write_bytes_atomic(target, b"replacement")
        self.assertEqual(target.read_bytes(), b"original")
        self.assertEqual(list(self.directory.glob(".plan.json.*.tmp")), [])

    def test_check_archive_rejects_malformed_gate_and_handles_top_level_skill_gate(self):
        manifest = {
            "manifest_version": 1,
            "id": "demo",
            "version": "1.0.0",
            "name": "Demo",
            "contributes": {
                "assistant": [{
                    "id": "main",
                    "skills": ["demo"],
                    "gate": "assistant/gate.json",
                }],
            },
        }
        bad_gate = archive(manifest, [
            ("demo/SKILL.md", b"# Skill\n", 0o644),
            ("assistant/gate.json", b'["not", "an", "object"]', 0o644),
        ])
        with self.assertRaisesRegex(ValueError, "gate must be a JSON object"):
            publisher.check_archive(bad_gate, manifest)

        good_gate = archive(manifest, [
            ("demo/SKILL.md", b"# Skill\n", 0o644),
            ("demo/check.py", b"print('ok')\n", 0o644),
            ("assistant/gate.json", catalog.encode({"script": "demo/check.py"}), 0o644),
        ])
        self.assertEqual(publisher.check_archive(good_gate, manifest), [])

    def test_push_strips_package_dist_override_and_github_token_from_package_env(self):
        captured_env = {}
        candidate_manifest = {"manifest_version": 1, "id": "demo", "version": "1.0.1", "name": "Demo"}
        raw, _ = self.write_signed(self.body)
        dist_dir = self.directory / "dist"
        dist_dir.mkdir()
        built_archive = archive(candidate_manifest)

        def fake_run(cmd, *args, **kwargs):
            captured_env.update(kwargs.get("env", {}))
            (dist_dir / oci.filename("demo", "1.0.1")).write_bytes(built_archive)
            return mock.Mock(returncode=0)

        server = fake_oci.FakeRegistry()
        args = argparse.Namespace(
            repository=publisher.SOURCE_REPOSITORY,
            repository_id=publisher.SOURCE_REPOSITORY_ID,
            ref="refs/heads/main",
            head_sha=SHA,
            confirm_cutover=True,
            mode="versions",
            output=str(self.directory / "push-out"),
            catalog=str(self.catalog_path),
            distribution_repository=publisher.DISTRIBUTION_REPOSITORY,
        )
        env = isolated_environ(
            GHCR_TOKEN="synthetic-ghcr",
            GITHUB_ACTOR="synthetic-actor",
            GITHUB_TOKEN="synthetic-github-token",
            PERSONA_PACKAGE_DIST=str(self.directory / "custom-dist"),
        )
        real_registry = oci.Registry
        with mock.patch.object(catalog, "ROOT", self.directory), \
                mock.patch.object(publisher, "cutover_gate"), \
                mock.patch.object(publisher, "resolve_plan",
                                  return_value=([{"manifest": candidate_manifest, "tags": [], "packages": []}], [])), \
                mock.patch.object(publisher.manifests, "ids", return_value=["demo"]), \
                mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                mock.patch.object(publisher.catalog_l10n, "catalog_diff_ids", return_value=[]), \
                mock.patch.object(publisher.subprocess, "run", side_effect=fake_run), \
                mock.patch.object(publisher.oci, "Registry",
                                  side_effect=lambda path, token, username:
                                  real_registry(path, token, username, transport=server)), \
                mock.patch.dict(os.environ, env, clear=True):
            publisher.push(args)
        self.assertNotIn("PERSONA_PACKAGE_DIST", captured_env)
        self.assertNotIn("GITHUB_TOKEN", captured_env)
        self.assertNotIn("GHCR_TOKEN", captured_env)
        self.assertEqual(captured_env.get("PERSONA_PACKAGE_VERSION"), "1.0.1")

    def test_validate_plan_and_check_archive_reject_malformed_containers_cleanly(self):
        raw, body = catalog.verified(self.catalog_path)
        bad_plan = {
            "repository_id": publisher.SOURCE_REPOSITORY_ID,
            "head_sha": SHA,
            "mode": "versions",
            "base_payload_sha256": oci.digest(raw),
            "entries": "not-a-list",
            "removed_ids": [],
            "failed_extensions": [],
            "catalog_update_required": False,
        }
        with mock.patch.object(publisher, "resolve_plan", return_value=([], [])), \
                mock.patch.object(publisher.manifests, "ids", return_value=["demo"]):
            with self.assertRaisesRegex(ValueError, "plan entries must be a list"):
                publisher.validate_plan(bad_plan, raw, body, SHA)

        bad_node = dict(MINIMAL_MANIFEST, node="not-a-dict")
        with self.assertRaisesRegex(ValueError, "node runtime must be a JSON object"):
            publisher.check_archive(archive(bad_node), bad_node)


class PackageSetPreflightTests(unittest.TestCase):
    """Small synthetic files with an in-memory registry. No keys or network are needed."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = pathlib.Path(temporary.name)
        self.server = fake_oci.FakeRegistry()
        self.registry = self.server.client()
        self.platforms = ["darwin-arm64", "linux-amd64", "linux-arm64"]
        self.manifest = dict(MINIMAL_MANIFEST, runtime={
            "command": {platform: "bin/demo-" + platform for platform in self.platforms}})
        self.builds = []
        for platform in self.platforms:
            payload = self.bundle(platform)
            path = self.root / oci.filename("demo", "1.2.3", platform)
            path.write_bytes(payload)
            self.builds.append(publisher.BuiltPackage(platform, path, oci.digest(payload), len(payload)))

    def bundle(self, platform, content=b"program"):
        command = self.manifest["runtime"]["command"][platform]
        return archive(self.manifest, [(command, content + platform.encode(), 0o755)])

    def publish(self, previous=None):
        if previous is None:
            previous = [None] * len(self.builds)
        return publisher.publish_package_set(self.registry, self.manifest, self.builds, previous)

    def assert_read_only(self):
        self.assertFalse(any(method not in ("GET", "HEAD") for method, _, _, _ in self.server.calls))

    def test_fixture_header_and_member_times_are_independent_of_the_clock(self):
        with mock.patch("time.time", return_value=1700000000):
            first = self.bundle(self.platforms[0])
        with mock.patch("time.time", return_value=1900000000):
            second = self.bundle(self.platforms[0])
        self.assertEqual(first, second)
        self.assertEqual(first[:2], bytes.fromhex("1f8b"))
        self.assertEqual(int.from_bytes(first[4:8], "little"), 0)
        with tarfile.open(fileobj=io.BytesIO(first), mode="r:gz") as bundle:
            self.assertEqual([(member.mode, member.mtime) for member in bundle], [(0o644, 0), (0o755, 0)])
        self.assertNotEqual(first, self.bundle(self.platforms[0], b"other program"))

    def test_rejects_incomplete_or_reordered_platforms_before_registry_access(self):
        for builds in ([], self.builds[:-1], self.builds[::-1], self.builds[:1] * len(self.builds)):
            with self.subTest(platforms=[build.platform for build in builds]):
                with self.assertRaisesRegex(ValueError, "incomplete rebuilt"):
                    publisher.publish_package_set(self.registry, self.manifest, builds, [None] * len(builds))
        with self.assertRaisesRegex(ValueError, "incomplete rebuilt"):
            self.publish([None])
        self.assertEqual(self.server.calls, [])

    def test_late_conflict_is_checked_before_publishing_an_earlier_platform(self):
        last = self.builds[-1]
        self.server.preload(self.bundle(last.platform, b"late change"), last.platform)
        before = dict(self.server.manifests)
        with self.assertRaisesRegex(ValueError, "bump version"):
            self.publish()
        self.assert_read_only()
        self.assertEqual(self.server.manifests, before)

    def test_previously_verified_tag_cannot_disappear_during_a_rebuild(self):
        last = self.builds[-1]
        previous = [None, None, publisher.package_descriptor(
            "demo", "sha256:" + "1" * 64, last.digest[7:], last.size, last.platform)]
        with self.assertRaisesRegex(ValueError, "changed during package build"):
            self.publish(previous)
        self.assert_read_only()

    def test_matching_tag_that_appears_during_build_is_reused(self):
        last = self.builds[-1]
        self.server.preload(last.path.read_bytes(), last.platform)
        result = self.publish()
        self.assertEqual([row["platforms"][0] for row in result], self.platforms)
        self.assertEqual([row["sha256"] for row in result], [b.digest[7:] for b in self.builds])
        written = [url.rsplit("/", 1)[-1] for method, url, _, _ in self.server.calls
                   if method == "PUT" and "/manifests/" in url]
        self.assertEqual(written, [oci.version_tag("1.2.3", platform) for platform in self.platforms[:-1]])

    def test_changed_local_bytes_with_the_same_size_are_not_uploaded(self):
        first = self.builds[0]
        original = first.path.read_bytes()
        first.path.write_bytes(original[:-1] + bytes([original[-1] ^ 1]))
        with self.assertRaisesRegex(ValueError, "changed after verification"):
            self.publish()
        self.assert_read_only()
        self.assertFalse(self.server.blobs)

    def test_failure_after_first_upload_keeps_a_resumable_subset(self):
        second = self.builds[1]
        original = second.path.read_bytes()
        second.path.write_bytes(b"new build")
        with self.assertRaisesRegex(ValueError, "changed after verification"):
            self.publish()
        tags = [tag for tag in self.server.manifests if not tag.startswith("sha256:")]
        self.assertEqual(tags, [oci.version_tag("1.2.3", self.platforms[0])])
        self.assertNotIn(oci.digest(b"new build"), self.server.blobs)
        second.path.write_bytes(original)
        resumed = self.publish()
        self.assertEqual([row["sha256"] for row in resumed], [b.digest[7:] for b in self.builds])

    def test_local_read_guards_use_small_inputs(self):
        sample = self.root / "small"
        sample.write_bytes(b"five!")
        with mock.patch.object(publisher, "PACKAGE_MOST", 4):
            with self.assertRaisesRegex(ValueError, "compressed byte limit"):
                publisher.local_package_bytes(sample)
            sample.write_bytes(b"four")
            self.assertEqual(publisher.local_package_bytes(sample), b"four")
        sample.write_bytes(b"")
        with self.assertRaisesRegex(ValueError, "compressed byte limit"):
            publisher.local_package_bytes(sample)
        link = self.root / "link"
        link.symlink_to(sample)
        for path in (link, self.root):
            with self.assertRaisesRegex(ValueError, "regular file"):
                publisher.local_package_bytes(path)
        with self.assertRaisesRegex(ValueError, "could not read"):
            publisher.local_package_bytes(self.root / "absent")


class PlatformPackageTests(CatalogFixture, unittest.TestCase):
    """A server-only extension is published as one package per platform (nwverse/persona#44695)."""

    COMMAND = {"linux-amd64": "bin/demo-linux-amd64", "linux-arm64": "bin/demo-linux-arm64",
               "darwin-amd64": "bin/demo-darwin-amd64", "darwin-arm64": "bin/demo-darwin-arm64"}

    def setUp(self):
        super().setUp()
        self.entry["packages"][0]["url"] = "oci:ghcr.io/" + oci.repository("demo") + "@sha256:" + "1" * 64
        self.raw, _ = self.write_signed(self.body)
        self.manifest = dict(self.entry["manifest"], version="2.0.0", runtime={"command": self.COMMAND})
        self.server = fake_oci.FakeRegistry()
        self.real_run = subprocess.run
        self.builds = 0
        self.program = b"program"
        self.platform_programs = {}
        self.build_archive = archive
        self.output = 0

    def run_or_package(self, command, *args, **kwargs):
        if not str(command[0]).endswith("package.sh"):
            return self.real_run(command, *args, **kwargs)
        self.builds += 1
        dist = self.directory / "dist"
        dist.mkdir(exist_ok=True)
        programs = {
            platform: (path, self.platform_programs.get(platform, self.program) + platform.encode(), 0o755)
            for platform, path in self.manifest["runtime"]["command"].items()
        }
        (dist / oci.filename("demo", "2.0.0")).write_bytes(self.build_archive(self.manifest, programs.values()))
        for platform, program in programs.items():
            (dist / oci.filename("demo", "2.0.0", platform)).write_bytes(self.build_archive(self.manifest, [program]))
        return mock.Mock(returncode=0)

    def push(self):
        self.output += 1
        output = self.directory / f"push-{self.output}"
        args = argparse.Namespace(
            repository=publisher.SOURCE_REPOSITORY, repository_id=publisher.SOURCE_REPOSITORY_ID,
            ref="refs/heads/main", head_sha=SHA, confirm_cutover=True, mode="versions", output=str(output),
            catalog=str(self.catalog_path), distribution_repository=publisher.DISTRIBUTION_REPOSITORY)
        real_registry = oci.Registry
        with self.source(), mock.patch.object(catalog, "ROOT", self.directory), \
                mock.patch.object(publisher, "cutover_gate"), \
                mock.patch.object(publisher.subprocess, "run", side_effect=self.run_or_package), \
                mock.patch.object(publisher.oci, "Registry", side_effect=lambda path, token, username:
                                  real_registry(path, token, username, transport=self.server)), \
                mock.patch.dict(os.environ, isolated_environ(GHCR_TOKEN="synthetic", GITHUB_ACTOR="synthetic"), clear=True):
            publisher.push(args)
        return catalog.loads((output / "plan.json").read_bytes())

    @contextlib.contextmanager
    def source(self):
        with mock.patch.object(publisher.manifests, "ids", return_value=["demo"]), \
                mock.patch.object(publisher.manifests, "packaged", return_value=self.manifest), \
                mock.patch.object(publisher.manifests, "tags", return_value=self.entry["tags"]), \
                mock.patch.object(publisher.index, "effective_changed_ids", return_value=None), \
                mock.patch.object(publisher.catalog_l10n, "load_registry", return_value={}), \
                mock.patch.object(publisher.catalog_l10n, "catalog_diff_ids", return_value=[]):
            yield

    def test_only_server_programs_are_split(self):
        everywhere = sorted(self.COMMAND)
        for change, expected in (
            ({}, everywhere),
            ({"contributes": {"skills": [{"id": "s", "dir": "skills/s"}], "ui": [{"id": "page"}]}}, everywhere),
            ({"runtime": {"command": "bin/launcher"}}, []),
            ({"runtime": {"mode": "deno", "source": {}}}, []),
            ({"runtime": {"command": {"linux-amd64": "bin/demo"}}}, []),
            ({"runtime": None}, []),
            ({"node": {"command": {"darwin-arm64": "bin/node"}}}, []),
            ({"contributes": {"skills": [{"id": "s", "programs": {"tool": {"linux-amd64": "bin/tool"}}}]}}, []),
            ({"contributes": {"ui": [{"id": "page"}, {"id": "web", "web_bundle": {"path": "web/static/page"}}]}}, []),
            ({"contributes": {"web_shells": [{"id": "shell", "dir": "web/shell"}]}}, []),
        ):
            with self.subTest(change=change):
                self.assertEqual(catalog.package_platforms(dict(self.manifest, **change)), expected)

    def test_publication_lists_one_package_per_platform(self):
        plan = self.push()
        self.assertEqual(plan["failed_extensions"], [])
        self.assertEqual(self.builds, 1)
        packages = plan["entries"][0]["packages"]
        self.assertEqual([p["platforms"] for p in packages], [[p] for p in sorted(self.COMMAND)])
        self.assertEqual(sorted(tag for tag in self.server.manifests if not tag.startswith("sha256:")),
                         sorted(oci.version_tag("2.0.0", p) for p in self.COMMAND))
        for package in packages:
            platform = package["platforms"][0]
            _, files, _ = publisher.scan_archive(self.server.blobs["sha256:" + package["sha256"]], "demo")
            self.assertEqual([name for name in files if name.startswith("bin/")], [self.COMMAND[platform]])
        with self.source():
            body = catalog.loads(publisher.generate_payload(plan, self.catalog_path, SHA,
                                                            lambda path: oci.Registry(path, transport=self.server)))
        self.assertEqual(body["extensions"][0]["packages"], packages)

    def test_a_complete_earlier_push_is_reused(self):
        first = self.push()
        self.program = b"later source"
        second = self.push()
        self.assertEqual(second["entries"], first["entries"])
        self.assertEqual(self.builds, 1)

    def test_a_partial_earlier_push_resumes_with_the_same_bytes_only(self):
        first = self.push()
        missing = oci.version_tag("2.0.0", "linux-arm64")
        del self.server.manifests[missing]
        resumed = self.push()
        self.assertEqual(resumed["entries"], first["entries"])
        self.assertIn(missing, self.server.manifests)

        # One version never mixes programs built from different sources.
        del self.server.manifests[missing]
        self.program = b"later source"
        mixed = self.push()
        self.assertEqual(mixed["entries"], [])
        self.assertIn("bump version", mixed["failed_extensions"][0]["error"])
        self.assertNotIn(missing, self.server.manifests)

    def test_completed_and_missing_platforms_are_checked_before_any_upload(self):
        platforms = sorted(self.COMMAND)
        for missing in platforms:
            with self.subTest(missing=missing):
                self.server = fake_oci.FakeRegistry()
                self.platform_programs.clear()
                first = self.push()
                self.assertEqual(first["failed_extensions"], [])
                del self.server.manifests[oci.version_tag("2.0.0", missing)]
                # Only the last surviving platform has different bytes.
                # Every earlier surviving package still matches.
                changed = next(p for p in reversed(platforms) if p != missing)
                self.platform_programs[changed] = b"different program"
                self.assert_resume_refused_without_uploads("bump version")

    def assert_resume_refused_without_uploads(self, reason):
        before_tags = dict(self.server.manifests)
        before_blobs = dict(self.server.blobs)
        self.server.calls.clear()
        result = self.push()
        self.assertEqual(result["entries"], [])
        self.assertEqual(len(result["failed_extensions"]), 1)
        self.assertIn(reason, result["failed_extensions"][0]["error"])
        self.assertEqual(self.server.manifests, before_tags)
        self.assertEqual(self.server.blobs, before_blobs)
        self.assertFalse(any(call[0] in ("POST", "PUT", "PATCH", "DELETE") for call in self.server.calls))

    def test_partial_resume_across_build_times_writes_only_missing_tags(self):
        first = self.push()
        self.assertEqual(first["failed_extensions"], [])
        missing = {oci.version_tag("2.0.0", p) for p in ("darwin-amd64", "linux-arm64")}
        for tag in missing:
            del self.server.manifests[tag]
        self.server.calls.clear()
        real_archive = archive

        def later_archive(*args, **kwargs):
            # Advance the synthetic fixture clock only, never a registry
            # operation or the publisher's deadlines.
            with mock.patch("time.time", return_value=1900000000):
                return real_archive(*args, **kwargs)

        with mock.patch.object(self, "build_archive", side_effect=later_archive):
            resumed = self.push()
        self.assertEqual(resumed["entries"], first["entries"])
        self.assertEqual(resumed["failed_extensions"], [])
        self.assertEqual(self.builds, 2)
        updated = [url.rsplit("/", 1)[-1] for method, url, _, _ in self.server.calls
                   if method == "PUT" and "/manifests/" in url]
        self.assertEqual(sorted(updated), sorted(missing))

    def test_a_plan_must_hold_exactly_the_platforms_of_the_manifest(self):
        plan = self.push()
        _, body = catalog.verified(self.catalog_path)
        good = plan["entries"][0]["packages"]
        whole = {key: value for key, value in good[0].items() if key != "platforms"}
        with self.source():
            publisher.validate_plan(plan, self.raw, body, SHA)
            for packages in (good[1:], [whole], [*good, whole], [*good, good[0]], [dict(good[0], extra=1), *good[1:]]):
                changed = copy.deepcopy(plan)
                changed["entries"][0]["packages"] = packages
                with self.subTest(packages=len(packages)), self.assertRaisesRegex(ValueError, "packages"):
                    publisher.validate_plan(changed, self.raw, body, SHA)

    def test_a_platform_package_holds_no_other_platforms_program(self):
        own = (self.COMMAND["linux-amd64"], b"own", 0o755)
        other = (self.COMMAND["darwin-arm64"], b"other", 0o755)
        self.assertEqual(publisher.check_archive(archive(self.manifest, [own]), self.manifest, strict=True,
                                                 platform="linux-amd64"), [])
        with self.assertRaisesRegex(ValueError, "another platform"):
            publisher.check_archive(archive(self.manifest, [own, other]), self.manifest, platform="linux-amd64")


if __name__ == "__main__":
    unittest.main()
