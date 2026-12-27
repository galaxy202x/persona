#!/usr/bin/env python3
"""Single catalog and raw-payload validation, entirely synthetic."""
import copy
import pathlib
import subprocess
import sys
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import config_form
import index
from test_support import CatalogFixture

# Full 40-hex SHAs used by the continuity tests. Repeated letters keep them clearly synthetic and
# avoid short letter-plus-digit placeholders that could be mistaken for real extension identifiers.
SOURCE_SHA = "a" * 40
BASE_SHA = "b" * 40
PREDECESSOR_SHA = "c" * 40


class RepositoryHostsFloorTests(unittest.TestCase):
    def test_repository_hosts_older_hubs_refuse_need_a_floor(self):
        """The release that declares them keeps the previous one for older Hubs, or is not published at all."""
        base = {"manifest_version": 1, "id": "demo", "name": "Demo"}
        previous = {"manifest": dict(base, version="0.1.8"), "packages": []}

        def manifest(hosts, floor=None):
            out = dict(base, version="0.2.0", contributes={"repository_providers": [{"hosts": hosts}]})
            out["engines"] = {"extension_protocol": 1, **({"persona": floor} if floor else {})}
            return out
        later = f">={catalog.REPOSITORY_HOSTS_REFUSED_BUILD + 1}"
        for hosts in (["gitlab.com"], ["config:instance_url"], ["code.example.com", "config:instance_url"]):
            for floor in (None, ">=1", f">={catalog.REPOSITORY_HOSTS_REFUSED_BUILD}", "<209912312359"):
                with self.subTest(hosts=hosts, floor=floor), self.assertRaisesRegex(ValueError, "engines.persona"):
                    catalog.needs_fallback(manifest(hosts, floor), previous)
            self.assertTrue(catalog.needs_fallback(manifest(hosts, later), previous))
        self.assertFalse(catalog.needs_fallback(manifest(["code.example.com"]), previous))
        self.assertFalse(catalog.needs_fallback(dict(manifest([]), contributes={}), previous))


class CatalogTests(CatalogFixture, unittest.TestCase):
    def test_valid_single_catalog(self):
        self.assertTrue(index.check(self.catalog_path))

    def test_duplicate_id_fails(self):
        self.body["extensions"].append(copy.deepcopy(self.entry))
        with self.assertRaisesRegex(ValueError, "duplicate"):
            catalog.validate_payload(self.body)

    def test_tags_in_manifest_fail(self):
        self.entry["manifest"]["tags"] = ["synthetic"]
        with self.assertRaisesRegex(ValueError, "tags"):
            catalog.validate_payload(self.body)

    def test_bad_archive_descriptors_fail(self):
        for values in ({"sha256": "x"}, {"size": True}, {"size": -1}, {"platforms": ["../../demo"]}, {"platform": "linux-amd64"}, {"platforms": ["linux-amd64", "darwin-arm64"]}, {"platforms": []}):
            body = copy.deepcopy(self.body)
            body["extensions"][0]["packages"][0].update(values)
            with self.assertRaises(ValueError):
                catalog.validate_payload(body)

    def test_duplicate_json_keys_fail(self):
        with self.assertRaisesRegex(ValueError, "duplicate JSON"):
            catalog.loads('{"payload":"a", "payload":"b"}')

    def test_non_json_constants_fail(self):
        for value in ("NaN", "Infinity", "-Infinity"):
            with self.assertRaisesRegex(ValueError, "non-JSON"):
                catalog.loads('{"value":' + value + '}')

    def test_plain_unsigned_catalog_fails(self):
        self.catalog_path.write_bytes(catalog.encode(self.body))
        self.assertFalse(index.check(self.catalog_path))

    def test_old_plugins_only_catalog_fails(self):
        body = dict(self.body)
        body["plugins"] = body.pop("extensions")
        with self.assertRaisesRegex(ValueError, "extensions"):
            catalog.validate_payload(body)

    def test_multiple_platform_packages_preserve_mapping(self):
        package = self.entry["packages"][0]
        self.entry["packages"] = [dict(package, platforms=["linux-amd64"]), dict(package, platforms=["darwin-arm64"])]
        self.assertEqual(catalog.validate_payload(self.body), self.body)
        self.entry["packages"].append(dict(package, platforms=["linux-amd64"]))
        with self.assertRaisesRegex(ValueError, "duplicate package"):
            catalog.validate_payload(self.body)

    def release(self, version="2.0.0", persona=">=202611250000"):
        return {"manifest": dict(self.entry["manifest"], version=version, engines={"persona": persona}),
                "packages": copy.deepcopy(self.entry["packages"])}

    def test_release_section_is_guarded_and_top_level_stays_compatible(self):
        release = self.release()
        release["manifest"]["configuration"] = {"type": "object", "properties": {
            "example": {"type": "string", "section": "connection"},
        }}
        release["l10n"] = {"en": {"name": "Current demo"}}
        self.entry["releases"] = [release]
        config_form.check(self.entry["manifest"], allow_section=False)
        self.assertEqual(catalog.validate_payload(self.body), self.body)
        self.assertEqual(catalog.entry_inventory(self.entry)["manifest"], release["manifest"])
        self.entry.pop("releases")
        self.entry.update(release)
        with self.assertRaisesRegex(ValueError, "top-level.*section"):
            catalog.validate_payload(self.body)

    def test_top_level_rejects_manifest_fields_added_after_the_baseline(self):
        self.entry["manifest"]["upgrade"] = {"backup": "required"}
        with self.assertRaisesRegex(ValueError, "top-level.*upgrade"):
            catalog.validate_payload(self.body)

    def test_release_array_accepts_sixteen_newer_versions(self):
        releases = [self.release(f"2.{i}.0") for i in reversed(range(16))]
        self.entry["releases"] = releases
        self.assertEqual(catalog.validate_payload(self.body), self.body)
        for bad in ([], None, {}, [self.release("3.0.0"), *releases]):
            with self.subTest(bad=bad), self.assertRaisesRegex(ValueError, "releases"):
                self.entry["releases"] = bad
                catalog.validate_payload(self.body)

    def test_release_identity_and_fields_are_strict(self):
        for change, error in (
            ({"id": "other"}, "id"), ({"version": "1.2.3"}, "version"),
            ({"version": "1.2.3-rc.1"}, "version"), ({"version": "1.2"}, "version"),
            ({"icon": "assets/icon.png"}, "icon"), ({"tags": []}, "tags"), ({"replaces": "former"}, "replaces"),
        ):
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, error):
                release = self.release()
                release["manifest"].update(change)
                self.entry["releases"] = [release]
                catalog.validate_payload(self.body)
        release = self.release()
        for bad in ("not a release", {}, dict(release, tags=[]), dict(release, l10n=[])):
            with self.subTest(bad=bad), self.assertRaisesRegex(ValueError, "release"):
                self.entry["releases"] = [bad]
                catalog.validate_payload(self.body)

    def test_release_versions_follow_semver_precedence(self):
        self.entry["manifest"]["version"] = "2.0.0-beta.2"
        self.entry["releases"] = [self.release(v) for v in ("2.0.0", "2.0.0-beta.10", "2.0.0-beta.3")]
        catalog.validate_payload(self.body)
        for bad in ("2.0.0-beta.10", "2.0.0-beta.11"):
            with self.subTest(bad=bad), self.assertRaisesRegex(ValueError, "version"):
                self.entry["releases"][-1]["manifest"]["version"] = bad
                catalog.validate_payload(self.body)

    def test_release_requires_a_strictly_higher_hub_floor(self):
        self.entry["manifest"]["engines"] = {"persona": ">=202611240000"}
        release = self.release(persona="<202701010000 >=202611010000 >=202611250000")
        self.entry["releases"] = [release]
        catalog.validate_payload(self.body)
        for engines in ({}, {"persona": "<202701010000"}, {"persona": ">=202611240000"},
                        {"persona": ">=202611230000"}, {"persona": ">202611250000"},
                        {"persona": ">=202611250000 <202611250000"}):
            with self.subTest(engines=engines), self.assertRaisesRegex(ValueError, "engines.persona"):
                release["manifest"]["engines"] = engines
                catalog.validate_payload(self.body)

    def test_release_packages_are_checked_independently(self):
        release = self.release()
        self.entry["releases"] = [release]
        package = self.entry["packages"][0]
        for packages in (
            [], [dict(package, sha256="xyz")], [dict(package, size=catalog.PACKAGE_MOST + 1)],
            [dict(package, url=" ")], [dict(package, platforms=["linux-amd64"])] * 2,
        ):
            with self.subTest(packages=packages), self.assertRaisesRegex(ValueError, "packages?|archive"):
                release["packages"] = packages
                catalog.validate_payload(self.body)


    def test_generation_accepts_source_and_legacy_distribution_identities(self):
        generation = {
            "repository": catalog.SOURCE_REPOSITORY,
            "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": "sha256:" + "1" * 64,
            "source_commit": "1" * 40,
            "source_inventory_hash": "sha256:" + "2" * 64,
            "mode": "versions",
        }
        for repository, repository_id in catalog.CATALOG_REPOSITORIES:
            candidate = dict(generation, repository=repository, repository_id=repository_id)
            self.assertEqual(catalog.validate_generation(candidate), candidate)
        for repository, repository_id in (
            (catalog.SOURCE_REPOSITORY, catalog.DISTRIBUTION_REPOSITORY_ID),
            (catalog.DISTRIBUTION_REPOSITORY, catalog.SOURCE_REPOSITORY_ID),
            ("nwverse/persona-extensions-next", catalog.DISTRIBUTION_REPOSITORY_ID),
        ):
            with self.subTest(repository=repository, repository_id=repository_id):
                with self.assertRaisesRegex(ValueError, "repository identity"):
                    catalog.validate_generation(dict(generation, repository=repository,
                                                      repository_id=repository_id))

    def test_icon_urls_accept_source_and_legacy_distribution_commits(self):
        self.entry["icon"] = "assets/icon.png"
        for repository, _ in catalog.CATALOG_REPOSITORIES:
            with self.subTest(repository=repository):
                self.entry["icon_url"] = catalog.icon_url(
                    "demo", "assets/icon.png", "1" * 40, repository=repository)
                catalog.validate_payload(self.body)
        self.assertEqual(
            catalog.icon_url("demo", "assets/icon.png", "1" * 40),
            f"https://raw.githubusercontent.com/{catalog.SOURCE_REPOSITORY}/{'1' * 40}/"
            "extensions/demo/assets/icon.png")
        self.entry["icon_url"] = catalog.icon_url(
            "demo", "assets/other.png", "1" * 40)
        with self.assertRaisesRegex(ValueError, "icon_url"):
            catalog.validate_payload(self.body)
        self.entry["icon_url"] = ("https://raw.githubusercontent.com/nwverse/persona-extensions-next/"
                                  + "1" * 40 + "/extensions/demo/assets/icon.png")
        with self.assertRaisesRegex(ValueError, "official HTTPS URL"):
            catalog.validate_payload(self.body)


    def test_deferred_extensions_validation_and_baseline_inheritance(self):
        generation = {
            "repository": catalog.SOURCE_REPOSITORY,
            "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": "sha256:" + "1" * 64,
            "source_commit": "a" * 40,
            "source_inventory_hash": "sha256:" + "2" * 64,
            "mode": "versions",
        }
        self.assertEqual(catalog.validate_generation(generation), generation)
        deferred = {"demo": "b" * 40, "new-extension": ""}
        self.assertEqual(
            catalog.validate_generation(dict(generation, deferred_extensions=deferred)),
            dict(generation, deferred_extensions=deferred))
        # Healthy payloads keep the field absent; unknown fields remain forbidden.
        with self.assertRaisesRegex(ValueError, "provenance"):
            catalog.validate_generation(dict(generation, unexpected=True))
        for bad in (
            {"demo": "not-a-sha"},
            {"demo": "A" * 40},
            {"Bad_Id": "a" * 40},
            {"demo": "a" * 39},
            {"demo": "a" * 41},
            "demo",
            [("demo", "a" * 40)],
        ):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                catalog.validate_generation(dict(generation, deferred_extensions=bad))
        bootstrap = dict(generation, mode="bootstrap",
                        deferred_extensions={"demo": "a" * 40})
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            catalog.validate_generation(bootstrap)

        prior = dict(generation, source_commit="c" * 40,
                     deferred_extensions={"demo": "b" * 40})
        entries = {"demo": {"manifest": {"id": "demo"}}, "other": {"manifest": {"id": "other"}}}
        # An already-deferred failure keeps its earliest baseline, never the predecessor tip.
        self.assertEqual(
            catalog.build_deferred_extensions(["demo"], entries, prior),
            {"demo": "b" * 40})
        # A new failure of a published extension anchors at the predecessor source commit.
        self.assertEqual(
            catalog.build_deferred_extensions(["other"], entries, prior),
            {"other": "c" * 40})
        # A never-published extension uses the empty initial marker.
        self.assertEqual(
            catalog.build_deferred_extensions(["fresh"], entries, prior),
            {"fresh": ""})
        # Without a predecessor source commit a published failure cannot be anchored.
        with self.assertRaisesRegex(ValueError, "source_commit"):
            catalog.build_deferred_extensions(["other"], entries, {})
        self.assertEqual(catalog.deferred_extensions(None), {})


class PublishablePathTests(unittest.TestCase):
    def test_spec_directory_is_production_code_but_spec_files_are_tests(self):
        # The bare `spec` directory component must stay publishable: real Go packages live there.
        production = [
            "extensions/whatsapp/internal/wa/spec/spec.go",
            "extensions/telegram/internal/tg/spec/client.go",
            "extensions/demo/spec/spec.go",
            "extensions/demo/internal/spec/helper_test_other.go",
        ]
        test_only = [
            "extensions/demo/foo.spec.ts",
            "extensions/demo/foo.spec.js",
            "extensions/demo/foo.test.mjs",
            "extensions/demo/foo.test.cjs",
            "extensions/demo/tests/test_change.py",
            "extensions/demo/__tests__/change.py",
            "extensions/demo/test_change.py",
            "extensions/demo/internal/wa/spec/spec_test.go",
            "extensions/demo/internal/wa/foo_test.go",
            "extensions/demo/test/change.py",
        ]
        for path in production:
            self.assertIsNone(index.TEST_PATH.search(path), path)
        for path in test_only:
            self.assertIsNotNone(index.TEST_PATH.search(path), path)


class GitProvenanceTests(unittest.TestCase):
    def test_git_returns_stdout_on_success(self):
        completed = subprocess.CompletedProcess(["git"], 0, stdout=b"ok\n", stderr=b"")
        with mock.patch.object(index.subprocess, "run", return_value=completed) as run:
            self.assertEqual(index.git("rev-parse", "HEAD"), b"ok\n")
        self.assertEqual(run.call_args[0][0][:3], ["git", "-C", index.ROOT])
        self.assertEqual(run.call_args[1]["timeout"], 30)

    def test_git_nonzero_exit_raises_generic_value_error(self):
        completed = subprocess.CompletedProcess(
            ["git"], 1, stdout=b"", stderr=b"fatal: secret diagnostic path")
        with mock.patch.object(index.subprocess, "run", return_value=completed):
            with self.assertRaisesRegex(ValueError, "cannot read trusted git provenance") as caught:
                index.git("show", "x")
        self.assertNotIn("secret diagnostic", str(caught.exception))

    def test_git_missing_binary_fails_closed_without_cause(self):
        with mock.patch.object(index.subprocess, "run",
                               side_effect=FileNotFoundError("no such git binary")):
            with self.assertRaises(ValueError) as caught:
                index.git("rev-parse", "HEAD")
        self.assertEqual(str(caught.exception), "cannot read trusted git provenance")
        self.assertIsNone(caught.exception.__cause__)

    def test_git_timeout_fails_closed_without_cause(self):
        timeout = subprocess.TimeoutExpired(cmd=["git"], timeout=30)
        with mock.patch.object(index.subprocess, "run", side_effect=timeout):
            with self.assertRaises(ValueError) as caught:
                index.git("show", "x")
        self.assertEqual(str(caught.exception), "cannot read trusted git provenance")
        self.assertIsNone(caught.exception.__cause__)


class PublishableChangedIdsTests(unittest.TestCase):
    def _completed(self, stdout, returncode=0):
        return subprocess.CompletedProcess(["git"], returncode, stdout=stdout, stderr=b"")

    def test_parses_nul_separated_paths_and_filters_test_files(self):
        stdout = b"\0".join([
            b"extensions/demo/src/app.py",
            b"extensions/demo/tests/test_change.py",
            b"extensions/demo/persona-extension.json",
            b"extensions/demo/internal/wa/spec/spec.go",
            b"extensions/other/src/client.go",
        ]) + b"\0"
        with mock.patch.object(index.subprocess, "run", return_value=self._completed(stdout)):
            changed = index.publishable_changed_ids(SOURCE_SHA, BASE_SHA)
        self.assertEqual(changed, {"demo", "other"})

    def test_only_id_scopes_diff_to_one_extension(self):
        stdout = b"extensions/demo/src/a.py\0extensions/other/src/b.py\0"
        with mock.patch.object(index.subprocess, "run", return_value=self._completed(stdout)):
            changed = index.publishable_changed_ids(SOURCE_SHA, BASE_SHA, only_id="other")
        self.assertEqual(changed, {"other"})

    def test_non_string_only_id_is_rejected_before_git_runs(self):
        with mock.patch.object(index.subprocess, "run") as run:
            for bad_id in (123, ["demo"], {"demo"}, True):
                with self.subTest(bad_id=bad_id):
                    with self.assertRaisesRegex(ValueError, "only_id"):
                        index.publishable_changed_ids(SOURCE_SHA, BASE_SHA, only_id=bad_id)
        run.assert_not_called()

    def test_nonzero_exit_degrades_to_none(self):
        with mock.patch.object(index.subprocess, "run", return_value=self._completed(b"", 1)):
            self.assertIsNone(index.publishable_changed_ids(SOURCE_SHA, BASE_SHA))

    def test_os_error_degrades_to_none(self):
        with mock.patch.object(index.subprocess, "run", side_effect=OSError("git unavailable")):
            self.assertIsNone(index.publishable_changed_ids(SOURCE_SHA, BASE_SHA))

    def test_timeout_degrades_to_none(self):
        timeout = subprocess.TimeoutExpired(cmd=["git"], timeout=60)
        with mock.patch.object(index.subprocess, "run", side_effect=timeout):
            self.assertIsNone(index.publishable_changed_ids(SOURCE_SHA, BASE_SHA))


class EffectiveChangedIdsTests(unittest.TestCase):
    def test_invalid_predecessor_source_degrades_to_none(self):
        for prior_generation in ({}, {"source_commit": ""}, {"source_commit": "not-a-sha"}):
            with self.subTest(prior_generation=prior_generation):
                self.assertIsNone(index.effective_changed_ids(prior_generation, SOURCE_SHA))

    def test_deferred_baseline_is_scoped_to_its_own_extension(self):
        baseline_sha = "d" * 40
        prior_generation = {"source_commit": PREDECESSOR_SHA,
                            "deferred_extensions": {"demo": baseline_sha}}
        with mock.patch.object(index, "publishable_changed_ids", return_value={"demo"}) as changed:
            result = index.effective_changed_ids(prior_generation, SOURCE_SHA)
        self.assertEqual(result, {"demo"})
        self.assertEqual(changed.call_args_list[0].args, (PREDECESSOR_SHA, SOURCE_SHA))
        self.assertEqual(changed.call_args_list[1].args, (baseline_sha, SOURCE_SHA))
        self.assertEqual(changed.call_args_list[1].kwargs.get("only_id"), "demo")

    def test_empty_initial_baseline_skips_the_diff_window(self):
        prior_generation = {"source_commit": PREDECESSOR_SHA,
                            "deferred_extensions": {"fresh": ""}}
        with mock.patch.object(index, "publishable_changed_ids", return_value=set()) as changed:
            result = index.effective_changed_ids(prior_generation, SOURCE_SHA)
        self.assertEqual(result, set())
        self.assertEqual(changed.call_count, 1)


class BasePayloadStructureTests(CatalogFixture, unittest.TestCase):
    def test_non_object_json_is_rejected(self):
        for raw in (b"[]", b'"text"', b"123", b"true", b"null"):
            with self.subTest(raw=raw):
                with self.assertRaises(ValueError):
                    index.base_payload(raw)

    def test_signed_envelope_is_accepted(self):
        payload, signature = self.write_signed(self.body)
        returned_payload, signatures = index.base_payload(self.catalog_path.read_bytes())
        self.assertEqual(returned_payload, payload)
        self.assertEqual(signatures, [signature])

    def test_raw_payload_with_detached_signature_is_accepted(self):
        raw_payload = catalog.encode(self.body)
        signature = self.signature(raw_payload)
        returned_payload, signatures = index.base_payload(raw_payload, signature)
        self.assertEqual(returned_payload, raw_payload)
        self.assertEqual(signatures, [signature])


class TreeCatalogStructureTests(CatalogFixture, unittest.TestCase):
    def _git_patch(self, catalog_bytes, signature_bytes=None):
        def fake_git(*args):
            if args[0] != "show":
                raise AssertionError(args)
            if args[1].endswith("persona-extensions.json.sig"):
                if signature_bytes is None:
                    raise AssertionError("unexpected detached signature read")
                return signature_bytes
            return catalog_bytes
        return mock.patch.object(index, "git", side_effect=fake_git)

    def test_non_object_catalog_is_rejected(self):
        with self._git_patch(b"[]"):
            with self.assertRaises(ValueError):
                index.tree_catalog(BASE_SHA)

    def test_non_object_detached_signature_is_rejected(self):
        with self._git_patch(catalog.encode({"extensions": []}), b"[1, 2]"):
            with self.assertRaisesRegex(ValueError, "signature"):
                index.tree_catalog(BASE_SHA)

    def test_signed_envelope_tree_catalog(self):
        payload, signature = self.write_signed(self.body)
        with self._git_patch(self.catalog_path.read_bytes()):
            returned_payload, signatures = index.tree_catalog(BASE_SHA)
        self.assertEqual(returned_payload, payload)
        self.assertEqual(signatures, [signature])

    def test_raw_catalog_with_detached_signature(self):
        raw_payload = catalog.encode(self.body)
        signature = self.signature(raw_payload)
        with self._git_patch(raw_payload, catalog.encode(signature)):
            returned_payload, signatures = index.tree_catalog(BASE_SHA)
        self.assertEqual(returned_payload, raw_payload)
        self.assertEqual(signatures, [signature])


class TreeInventoryTests(unittest.TestCase):
    def test_nul_separated_paths_are_split_without_c_quoting(self):
        listed = (
            b"extensions/demo/persona-extension.json\0"
            b'extensions/odd"name/persona-extension.json\0'
            b"extensions/other/persona-extension.json\0"
        )
        shown = []

        def fake_git(*args):
            if args[0] == "ls-tree":
                self.assertEqual(args[:6], ("ls-tree", "-r", "-z", "--name-only", BASE_SHA, "--"))
                return listed
            self.assertEqual(args[0], "show")
            path = args[1].split(":", 1)[1]
            shown.append(path)
            if path.endswith("extensions/demo/persona-extension.json"):
                return catalog.encode({"id": "demo"})
            if path.endswith("extensions/other/persona-extension.json"):
                return catalog.encode({"id": "other"})
            raise AssertionError(f"unexpected show for {path}")

        with mock.patch.object(index, "git", side_effect=fake_git):
            inventory = index.tree_inventory(BASE_SHA)
        self.assertEqual([item["manifest"]["id"] for item in inventory], ["demo", "other"])
        self.assertEqual(shown, [
            "extensions/demo/persona-extension.json",
            "extensions/other/persona-extension.json",
        ])

    def test_non_object_manifest_is_rejected(self):
        listed = b"extensions/demo/persona-extension.json\0"

        def fake_git(*args):
            if args[0] == "ls-tree":
                return listed
            return b"[]"

        with mock.patch.object(index, "git", side_effect=fake_git):
            with self.assertRaisesRegex(ValueError, "manifest"):
                index.tree_inventory(BASE_SHA)

    def test_directory_id_mismatch_is_rejected(self):
        listed = b"extensions/demo/persona-extension.json\0"

        def fake_git(*args):
            if args[0] == "ls-tree":
                return listed
            return catalog.encode({"id": "other"})

        with mock.patch.object(index, "git", side_effect=fake_git):
            with self.assertRaisesRegex(ValueError, "id mismatch"):
                index.tree_inventory(BASE_SHA)


class CheckSourceHardeningTests(CatalogFixture, unittest.TestCase):
    def _generation(self, payload, inventory, *, mode="versions", deferred=None):
        generation = {
            "repository": catalog.SOURCE_REPOSITORY,
            "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": catalog.payload_hash(payload),
            "source_commit": SOURCE_SHA,
            "source_inventory_hash": catalog.inventory_hash(inventory),
            "mode": mode,
        }
        if deferred is not None:
            generation["deferred_extensions"] = deferred
        return generation

    def _run(self, prior_body, body, inventory, *, mode="versions", deferred=None, raw_prior=None):
        payload = raw_prior if raw_prior is not None else catalog.encode(prior_body)
        generation = self._generation(payload, inventory, mode=mode, deferred=deferred)
        with mock.patch.object(index, "git", return_value=b""), \
                mock.patch.object(index, "tree_inventory", return_value=inventory), \
                mock.patch.object(index, "publishable_changed_ids", return_value=None):
            index.check_source(generation, BASE_SHA, body, prior_payload=payload)
        return generation

    def test_deferred_published_extension_anchors_at_valid_predecessor(self):
        previous_entry = copy.deepcopy(self.entry)
        inventory = [catalog.entry_inventory(previous_entry)]
        prior_body = {
            "extensions": [previous_entry],
            "generation": {"source_commit": PREDECESSOR_SHA},
        }
        current_body = {"extensions": [copy.deepcopy(self.entry)]}
        self._run(prior_body, current_body, inventory, deferred={"demo": PREDECESSOR_SHA})

    def test_deferred_published_extension_rejects_empty_predecessor_source(self):
        previous_entry = copy.deepcopy(self.entry)
        inventory = [catalog.entry_inventory(previous_entry)]
        prior_body = {
            "extensions": [previous_entry],
            "generation": {"source_commit": ""},
        }
        current_body = {"extensions": [copy.deepcopy(self.entry)]}
        with self.assertRaisesRegex(ValueError, "source_commit"):
            self._run(prior_body, current_body, inventory, deferred={"demo": ""})

    def test_deferred_published_extension_rejects_non_string_predecessor_source(self):
        previous_entry = copy.deepcopy(self.entry)
        inventory = [catalog.entry_inventory(previous_entry)]
        prior_body = {
            "extensions": [previous_entry],
            "generation": {"source_commit": 123},
        }
        current_body = {"extensions": [copy.deepcopy(self.entry)]}
        with self.assertRaisesRegex(ValueError, "source_commit"):
            self._run(prior_body, current_body, inventory, deferred={"demo": PREDECESSOR_SHA})

    def test_deferred_first_release_keeps_empty_initial_baseline(self):
        inventory = [catalog.entry_inventory(copy.deepcopy(self.entry))]
        self._run({"extensions": []}, {"extensions": []}, inventory, deferred={"demo": ""})

    def test_deferred_descriptor_compare_is_type_strict(self):
        previous_entry = copy.deepcopy(self.entry)
        previous_entry["packages"][0]["size"] = 1
        current_entry = copy.deepcopy(self.entry)
        current_entry["packages"][0]["size"] = True
        inventory = [catalog.entry_inventory(previous_entry)]
        prior_body = {
            "extensions": [previous_entry],
            "generation": {"source_commit": PREDECESSOR_SHA},
        }
        current_body = {"extensions": [current_entry]}
        with self.assertRaisesRegex(ValueError, "package descriptors"):
            self._run(prior_body, current_body, inventory, deferred={"demo": PREDECESSOR_SHA})

    def test_non_object_predecessor_payload_is_rejected(self):
        payload = b"[]"
        generation = self._generation(payload, [])
        with mock.patch.object(index, "git", return_value=b""), \
                mock.patch.object(index, "tree_inventory", return_value=[]), \
                mock.patch.object(index, "publishable_changed_ids", return_value=None):
            with self.assertRaisesRegex(ValueError, "predecessor catalog"):
                index.check_source(generation, BASE_SHA, {"extensions": []}, prior_payload=payload)

    def test_non_object_predecessor_generation_is_rejected(self):
        entry = copy.deepcopy(self.entry)
        inventory = [catalog.entry_inventory(entry)]
        prior_body = {"extensions": [entry], "generation": "broken"}
        with self.assertRaisesRegex(ValueError, "predecessor generation"):
            self._run(prior_body, {"extensions": [entry]}, inventory)

    def _frozen_bootstrap_prior(self, *, omit_packages=False, bad_url=None,
                                bad_package=None, include_releases=False, count=None):
        total = count if count is not None else catalog.BOOTSTRAP_ENTRY_COUNT
        entries = []
        for index_number in range(total):
            extension_id = f"demo-{index_number:02d}"
            entry = {"manifest": {"id": extension_id}}
            if include_releases:
                entry["releases"] = []
            if not omit_packages:
                if bad_package is not None:
                    entry["packages"] = [bad_package]
                elif bad_url is not None:
                    entry["packages"] = [{"url": bad_url}]
                else:
                    entry["packages"] = [{"url": f"release:{extension_id}/pkg.tar.gz"}]
            entries.append(entry)
        return {"extensions": entries}

    def test_bootstrap_accepts_frozen_release_catalog(self):
        self._run(self._frozen_bootstrap_prior(), {"extensions": []}, [], mode="bootstrap")

    def test_bootstrap_rejects_missing_packages(self):
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            self._run(self._frozen_bootstrap_prior(omit_packages=True),
                      {"extensions": []}, [], mode="bootstrap")

    def test_bootstrap_rejects_non_string_url(self):
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            self._run(self._frozen_bootstrap_prior(bad_url=7),
                      {"extensions": []}, [], mode="bootstrap")

    def test_bootstrap_rejects_non_object_package(self):
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            self._run(self._frozen_bootstrap_prior(bad_package="not-an-object"),
                      {"extensions": []}, [], mode="bootstrap")

    def test_bootstrap_rejects_non_release_url(self):
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            self._run(self._frozen_bootstrap_prior(bad_url="https://example.com/pkg.tar.gz"),
                      {"extensions": []}, [], mode="bootstrap")

    def test_bootstrap_rejects_wrong_entry_count(self):
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            self._run(self._frozen_bootstrap_prior(count=catalog.BOOTSTRAP_ENTRY_COUNT - 1),
                      {"extensions": []}, [], mode="bootstrap")

    def test_bootstrap_rejects_releases_in_predecessor(self):
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            self._run(self._frozen_bootstrap_prior(include_releases=True),
                      {"extensions": []}, [], mode="bootstrap")

    def test_bootstrap_rejects_releases_in_current_catalog(self):
        current_body = {"extensions": [{"manifest": {"id": "demo-00"}, "releases": []}]}
        with self.assertRaisesRegex(ValueError, "bootstrap"):
            self._run(self._frozen_bootstrap_prior(), current_body, [], mode="bootstrap")


class CheckEnvelopeHardeningTests(CatalogFixture, unittest.TestCase):
    def _check(self, raw_bytes, *, prior=b"payload", signatures=None,
               verified_payload=b"payload", verified_body=None):
        self.catalog_path.write_bytes(raw_bytes)
        if signatures is None:
            signatures = [{"alg": "ed25519", "key_id": "kid", "sig": "AA=="}]
        with mock.patch.object(catalog, "verified",
                               return_value=(verified_payload, verified_body or {})), \
                mock.patch.object(index, "tree_catalog", return_value=(prior, signatures)):
            return index.check(self.catalog_path, base_ref=BASE_SHA,
                               repository_id=catalog.SOURCE_REPOSITORY_ID)

    def test_non_object_wrapper_returns_false_instead_of_crashing(self):
        self.assertFalse(self._check(b"[1, 2, 3]"))

    def test_non_list_wrapper_signatures_returns_false(self):
        wrapper = catalog.encode({"payload": "payload", "signatures": "not-a-list"})
        self.assertFalse(self._check(wrapper))

    def test_non_list_base_signatures_returns_false(self):
        wrapper = catalog.encode({"payload": "payload", "signatures": []})
        self.assertFalse(self._check(wrapper, signatures={}))

    def test_identical_signatures_take_unchanged_fast_path(self):
        signatures = [{"alg": "ed25519", "key_id": "kid", "sig": "AA=="}]
        wrapper = catalog.encode({"payload": "payload", "signatures": signatures})
        self.assertTrue(self._check(wrapper, signatures=signatures))

    def test_bool_does_not_compare_equal_to_int_in_signatures(self):
        base_signatures = [{"alg": "ed25519", "key_id": "kid", "sig": 1}]
        wrapper_signatures = [{"alg": "ed25519", "key_id": "kid", "sig": True}]
        wrapper = catalog.encode({"payload": "payload", "signatures": wrapper_signatures})
        # Plain == would treat True and 1 as equal and wrongly take the unchanged fast path.
        self.assertFalse(self._check(wrapper, signatures=base_signatures))


class IndexHardeningRegressionTests(CatalogFixture, unittest.TestCase):
    def test_extension_named_test_is_not_filtered_out_by_test_path_regex(self):
        fake = subprocess.CompletedProcess(
            ["git"], 0, stdout=b"extensions/test/main.go\0extensions/test/main_test.go\0extensions/tests/app.py\0", stderr=b"",
        )
        with mock.patch.object(index.subprocess, "run", return_value=fake):
            changed = index.publishable_changed_ids(PREDECESSOR_SHA, SOURCE_SHA)
        self.assertEqual(changed, {"test", "tests"})

    def test_check_rejects_oversized_base_catalog_without_unbounded_read(self):
        oversized = self.directory / "oversized-base.json"
        oversized.write_bytes(b"x" * 64)
        with mock.patch.object(catalog, "verified", return_value=(b"{}", {"extensions": []})), \
                mock.patch.object(catalog, "MAX_CATALOG_BYTES", 16):
            self.assertFalse(index.check(
                self.catalog_path,
                base_catalog=oversized,
                base_ref=BASE_SHA,
                repository_id=catalog.SOURCE_REPOSITORY_ID,
            ))

    def test_deferred_entry_preserves_signed_icon_url_and_releases_and_rejects_tampering(self):
        old_icon_url = catalog.icon_url("demo", "assets/icon.png", PREDECESSOR_SHA)
        baseline_manifest = dict(self.entry["manifest"], version="1.0.0", engines={"persona": ">=202611230000"})
        release_manifest = dict(self.entry["manifest"], version="2.0.0", engines={"persona": ">=202612141557"})
        prior_entry = {
            "manifest": baseline_manifest,
            "packages": self.entry["packages"],
            "releases": [{"manifest": release_manifest, "packages": self.entry["packages"]}],
            "tags": [],
            "icon": "assets/icon.png",
            "icon_url": old_icon_url,
        }
        prior_body = {
            "market_version": 1,
            "signing_key": self.public,
            "extensions": [prior_entry],
            "generation": {
                "repository": catalog.SOURCE_REPOSITORY,
                "repository_id": catalog.SOURCE_REPOSITORY_ID,
                "base_catalog_hash": "sha256:" + "0" * 64,
                "source_commit": PREDECESSOR_SHA,
                "source_inventory_hash": "sha256:" + "1" * 64,
                "mode": "versions",
            },
        }
        prior_payload = catalog.encode(prior_body)
        source_inventory = [{"manifest": dict(release_manifest, version="2.1.0"), "tags": [], "icon": "assets/icon.png"}]
        generation = {
            "repository": catalog.SOURCE_REPOSITORY,
            "repository_id": catalog.SOURCE_REPOSITORY_ID,
            "base_catalog_hash": catalog.payload_hash(prior_payload),
            "source_commit": SOURCE_SHA,
            "source_inventory_hash": catalog.inventory_hash(source_inventory),
            "mode": "versions",
            "deferred_extensions": {"demo": PREDECESSOR_SHA},
        }
        current_body = copy.deepcopy(prior_body)
        current_body["generation"] = generation
        with mock.patch.object(index, "git"), \
                mock.patch.object(index, "tree_inventory", return_value=source_inventory), \
                mock.patch.object(index, "effective_changed_ids", return_value={"demo"}):
            index.check_source(generation, BASE_SHA, current_body, prior_payload=prior_payload)

            tampered_icon = copy.deepcopy(current_body)
            tampered_icon["extensions"][0]["icon_url"] = catalog.icon_url("demo", "assets/icon.png", SOURCE_SHA)
            with self.assertRaisesRegex(ValueError, "icon_url differs"):
                index.check_source(generation, BASE_SHA, tampered_icon, prior_payload=prior_payload)

            tampered_top = copy.deepcopy(current_body)
            tampered_top["extensions"][0]["manifest"]["name"] = "Tampered"
            with self.assertRaisesRegex(ValueError, "top-level compatibility release differs"):
                index.check_source(generation, BASE_SHA, tampered_top, prior_payload=prior_payload)


if __name__ == "__main__":
    unittest.main()
