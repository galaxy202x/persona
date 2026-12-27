#!/usr/bin/env python3
"""Tests for catalog-l10n.json validation and embedding into generated catalog entries."""
import json
import pathlib
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
import catalog_l10n
import manifest as manifests


def write_registry_file(testcase, payload):
    directory = tempfile.TemporaryDirectory()
    testcase.addCleanup(directory.cleanup)
    path = pathlib.Path(directory.name) / "catalog-l10n.json"
    if isinstance(payload, str):
        path.write_text(payload, encoding="utf-8")
    else:
        path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
    return path


def registry_payload(eid="demo", en=None, ja=None):
    en_value = {"name": "Demo", "description": "Short copy."}
    ja_value = {"name": "デモ", "description": "短い説明。"}
    if en:
        en_value.update(en)
    if ja:
        ja_value.update(ja)
    return {eid: {"en": en_value, "ja": ja_value}}


def package():
    return {"url": "oci:ghcr.io/nwverse/persona-extensions/demo@sha256:" + "a" * 64,
            "sha256": "a" * 64, "size": 123}


def plain_body():
    return {"market_version": 1, "name": "Synthetic market", "description": "fixture",
            "signing_key": catalog.APPROVED_PUBLIC_KEY,
            "extensions": [{
                "tags": ["demo"], "icon": "assets/icon.png",
                "manifest": {"manifest_version": 1, "id": "demo", "name": "Demo", "version": "1.0.0"},
                "packages": [package()],
            }]}


class RealRegistryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.registry = catalog_l10n.load_registry()
        if catalog.CATALOG.exists():
            _, market = catalog.verified()
            cls.catalog_ids = [entry["manifest"]["id"] for entry in market["extensions"]]
            cls.market_tagged = {entry["manifest"]["id"] for entry in market["extensions"] if entry.get("tags")}
        else:
            cls.catalog_ids = []
            cls.market_tagged = set()

    def test_registry_covers_source_and_signed_catalog_union(self):
        source_ids = manifests.ids()
        self.assertGreaterEqual(len(source_ids), 100)
        # The union rule allows the registry to hold ids present on either side (a deleted source id can
        # still be in the signed catalog; a merged new source can await cataloging).
        catalog_l10n.check_union(self.registry, source_ids, self.catalog_ids)
        tagged_ids = {eid for eid in source_ids if manifests.tags(eid)} | self.market_tagged
        untagged_ids = (set(source_ids) | set(self.catalog_ids)) - tagged_ids
        catalog_l10n.check_tag_coverage(self.registry, tagged_ids, untagged_ids)
        self.assertGreaterEqual(len(tagged_ids), 100)

    def test_every_translation_meets_the_hub_contract(self):
        # load_registry already enforces the ParseTranslation limits; assert the content shape too.
        for extension_id, translations in self.registry.items():
            self.assertEqual(set(translations), {"en", "ja"}, extension_id)
            for lang, text in translations.items():
                self.assertTrue(text["name"].strip(), (extension_id, lang))
                self.assertTrue(text["description"].strip(), (extension_id, lang))
                self.assertLessEqual(len(text["name"].strip()), catalog_l10n.NAME_MOST, (extension_id, lang))
                self.assertLessEqual(len(text["description"]), catalog_l10n.TEXT_MOST, (extension_id, lang))
                # Marketplace copy stays short: names are product names, descriptions one or two sentences.
                self.assertLessEqual(len(text["description"]), 600, (extension_id, lang, text["description"]))
                if "tags" in text:
                    self.assertTrue(1 <= len(text["tags"]) <= catalog_l10n.TAGS_MOST, (extension_id, lang))
                    for tag in text["tags"]:
                        self.assertTrue(1 <= len(tag.strip()) <= catalog_l10n.TAG_LONGEST, (extension_id, lang, tag))
                        if lang == "en":
                            self.assertIsNone(catalog_l10n.CJK_RE.search(tag), (extension_id, tag))


class CoverageUnionTests(unittest.TestCase):
    @staticmethod
    def entry(name="Keep", desc="Short copy."):
        return {"en": {"name": name, "description": desc},
                "ja": {"name": name, "description": "短い説明。"}}

    def test_deleted_source_id_still_in_signed_catalog_is_allowed_and_required(self):
        # A source id deleted in a removal PR can still be listed by the signed catalog during the
        # transition until the next catalog-update PR drops it.
        registry = {"keep": self.entry(), "gone": self.entry(name="Gone")}
        self.assertTrue(catalog_l10n.check_union(registry, ["keep"], ["keep", "gone"]))

    def test_new_source_id_not_yet_cataloged_is_allowed_and_required(self):
        registry = {"keep": self.entry(), "new": self.entry(name="New")}
        self.assertTrue(catalog_l10n.check_union(registry, ["keep", "new"], ["keep"]))

    def test_missing_union_id_fails(self):
        registry = {"keep": self.entry()}
        with self.assertRaisesRegex(catalog_l10n.L10nError, "missing catalog l10n for: gone"):
            catalog_l10n.check_union(registry, ["keep"], ["keep", "gone"])

    def test_id_outside_both_sets_is_rejected(self):
        registry = {"keep": self.entry(), "rogue": self.entry(name="Rogue")}
        with self.assertRaisesRegex(catalog_l10n.L10nError, "outside the source tree and signed catalog"):
            catalog_l10n.check_union(registry, ["keep"], ["keep"])

    def test_tag_coverage_requires_tags_for_tagged_entries_and_forbids_for_untagged(self):
        tagged = {"en": {"name": "Keep", "description": "Short copy.", "tags": ["Demo"]},
                  "ja": {"name": "Keep", "description": "短い説明。", "tags": ["デモ"]}}
        untagged = self.entry()
        self.assertTrue(catalog_l10n.check_tag_coverage({"a": tagged, "b": untagged}, ["a"], ["b"]))
        with self.assertRaisesRegex(catalog_l10n.L10nError, "missing localized tags for: a"):
            catalog_l10n.check_tag_coverage({"a": untagged}, ["a"], [])
        with self.assertRaisesRegex(catalog_l10n.L10nError, "localized tags present for untagged"):
            catalog_l10n.check_tag_coverage({"b": tagged}, [], ["b"])


class DiffTests(unittest.TestCase):
    @staticmethod
    def registry(eid="demo"):
        return {eid: {"en": {"name": "Demo EN", "description": "English short copy.", "tags": ["Demo"]},
                      "ja": {"name": "デモ", "description": "日本語の短い説明。", "tags": ["デモ"]}}}

    def test_plain_entry_drifts_until_applied(self):
        body = plain_body()
        registry = self.registry()
        self.assertEqual(catalog_l10n.catalog_diff_ids(registry, body), ["demo"])
        catalog_l10n.apply(body, registry)
        self.assertEqual(catalog_l10n.catalog_diff_ids(registry, body), [])

    def test_tags_only_addition_triggers_drift(self):
        body = plain_body()
        body["extensions"][0]["l10n"] = {
            "en": {"name": "Demo EN", "description": "English short copy."},
            "ja": {"name": "デモ", "description": "日本語の短い説明。"},
        }
        registry = self.registry()
        self.assertEqual(catalog_l10n.catalog_diff_ids(registry, body), ["demo"])
        catalog_l10n.apply(body, registry)
        self.assertEqual(body["extensions"][0]["l10n"]["en"]["tags"], ["Demo"])
        self.assertEqual(body["extensions"][0]["l10n"]["ja"]["tags"], ["デモ"])
        self.assertEqual(catalog_l10n.catalog_diff_ids(registry, body), [])

    def test_fallback_entry_compares_current_release_slot(self):
        body = plain_body()
        body["extensions"][0]["releases"] = [{
            "manifest": {"manifest_version": 1, "id": "demo", "name": "Demo", "version": "2.0.0",
                         "engines": {"persona": ">=202601010000"}},
            "packages": [package()],
        }]
        registry = self.registry()
        self.assertEqual(catalog_l10n.catalog_diff_ids(registry, body), ["demo"])
        catalog_l10n.apply(body, registry)
        self.assertEqual(catalog_l10n.catalog_diff_ids(registry, body), [])
        # The retained baseline top-level release must not gain registry text.
        self.assertNotIn("l10n", body["extensions"][0])
        self.assertEqual(body["extensions"][0]["releases"][0]["l10n"], registry["demo"])


class ApplyTests(unittest.TestCase):
    def setUp(self):
        self.registry = {"demo": {"en": {"name": "Demo EN", "description": "English short copy."},
                                 "ja": {"name": "デモ", "description": "日本語の短い説明。"}}}

    def test_plain_entry_gets_top_level_l10n_and_validates(self):
        body = plain_body()
        applied = catalog_l10n.apply(body, self.registry)
        self.assertEqual(applied, ["demo"])
        entry = body["extensions"][0]
        self.assertEqual(entry["l10n"], self.registry["demo"])
        catalog.validate_payload(body)

    def test_fallback_entry_gets_current_release_l10n_only(self):
        body = plain_body()
        entry = body["extensions"][0]
        entry["releases"] = [{
            "manifest": {"manifest_version": 1, "id": "demo", "name": "Demo", "version": "2.0.0",
                         "engines": {"persona": ">=202601010000"}},
            "packages": [package()],
        }]
        catalog_l10n.apply(body, self.registry)
        self.assertNotIn("l10n", entry)  # the retained baseline stays verbatim from the signed predecessor
        self.assertEqual(entry["releases"][0]["l10n"], self.registry["demo"])
        catalog.validate_payload(body)

    def test_unknown_ids_are_skipped_for_partial_fixtures(self):
        body = plain_body()
        self.assertEqual(catalog_l10n.apply(body, {"other": self.registry["demo"]}), [])
        self.assertNotIn("l10n", body["extensions"][0])


class RegistryParsingTests(unittest.TestCase):
    def write_registry(self, payload):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = pathlib.Path(directory.name) / "catalog-l10n.json"
        if isinstance(payload, str):
            path.write_text(payload, encoding="utf-8")
        else:
            path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
        return path

    def test_duplicate_json_keys_fail(self):
        path = self.write_registry('{"demo": {"en": {"name": "A", "description": "B"}, '
                                   '"ja": {"name": "あ", "description": "い"}}, '
                                   '"demo": {"en": {"name": "C", "description": "D"}, '
                                   '"ja": {"name": "う", "description": "え"}}}')
        with self.assertRaises(catalog_l10n.L10nError):
            catalog_l10n.load_registry(path)

    def test_missing_language_and_long_name_fail(self):
        path = self.write_registry({"demo": {"en": {"name": "Demo", "description": "x"}}})
        with self.assertRaisesRegex(catalog_l10n.L10nError, "missing language"):
            catalog_l10n.load_registry(path)
        long_name = "x" * 41
        path = self.write_registry({"demo": {
            "en": {"name": long_name, "description": "x"},
            "ja": {"name": "デモ", "description": "y"}}})
        with self.assertRaisesRegex(catalog_l10n.L10nError, "name exceeds 40"):
            catalog_l10n.load_registry(path)

    def test_unsupported_field_and_language_fail(self):
        path = self.write_registry({"demo": {
            "en": {"name": "Demo", "description": "x", "unknown": ["a"]},
            "ja": {"name": "デモ", "description": "y"}}})
        with self.assertRaisesRegex(catalog_l10n.L10nError, "unsupported field"):
            catalog_l10n.load_registry(path)
        path = self.write_registry({"demo": {
            "en": {"name": "Demo", "description": "x"},
            "ja": {"name": "デモ", "description": "y"},
            "fr": {"name": "Démo", "description": "z"}}})
        with self.assertRaisesRegex(catalog_l10n.L10nError, "unsupported language"):
            catalog_l10n.load_registry(path)

    def test_tags_validation_bounds_duplicates_and_cjk(self):
        good = self.write_registry({"demo": {
            "en": {"name": "Demo", "description": "x", "tags": ["Demo", "x" * 24]},
            "ja": {"name": "デモ", "description": "y", "tags": ["デモ", "あ" * 24]}}})
        loaded = catalog_l10n.load_registry(good)
        self.assertEqual(loaded["demo"]["en"]["tags"], ["Demo", "x" * 24])
        self.assertEqual(loaded["demo"]["ja"]["tags"], ["デモ", "あ" * 24])

        bad_cases = [
            ([], "1 to 16"),
            ([f"t{i}" for i in range(17)], "1 to 16"),
            ([""], "non-empty strings"),
            (["   "], "non-empty strings"),
            (["x" * 25], "exceeds 24 runes"),
            (["Demo", "demo"], "duplicate tag"),
            (["飞书"], "must not contain CJK"),
            ("Demo", "1 to 16"),
        ]
        for bad_tags, pattern in bad_cases:
            path = self.write_registry({"demo": {
                "en": {"name": "Demo", "description": "x", "tags": bad_tags},
                "ja": {"name": "デモ", "description": "y", "tags": ["デモ"]}}})
            with self.assertRaisesRegex(catalog_l10n.L10nError, pattern):
                catalog_l10n.load_registry(path)

    def test_cli_check_passes_on_the_real_registry(self):
        self.assertEqual(catalog_l10n.main(["check"]), 0)


class StrPathRegistryTests(unittest.TestCase):
    def test_string_path_loads_like_pathlib_path(self):
        path = write_registry_file(self, registry_payload())
        loaded_from_str = catalog_l10n.load_registry(str(path))
        loaded_from_path = catalog_l10n.load_registry(path)
        self.assertEqual(loaded_from_str, loaded_from_path)
        self.assertIn("demo", loaded_from_str)

    def test_string_path_missing_file_reports_basename_without_attribute_error(self):
        missing = pathlib.Path(tempfile.gettempdir()) / "catalog-l10n-missing.json"
        with self.assertRaisesRegex(catalog_l10n.L10nError,
                                    r"cannot read catalog-l10n-missing\.json"):
            catalog_l10n.load_registry(str(missing))

    def test_string_path_invalid_json_reports_basename(self):
        path = write_registry_file(self, "{not valid json")
        with self.assertRaisesRegex(catalog_l10n.L10nError, r"catalog-l10n\.json"):
            catalog_l10n.load_registry(str(path))

    def test_string_path_invalid_extension_id_reports_where_without_attribute_error(self):
        # The per-entry "where" label used to read path.name on the raw str path.
        path = write_registry_file(self, registry_payload(eid="Bad_Id"))
        with self.assertRaisesRegex(catalog_l10n.L10nError,
                                    r"catalog-l10n\.json: Bad_Id: invalid extension id"):
            catalog_l10n.load_registry(str(path))


class ControlCharacterTests(unittest.TestCase):
    def test_name_rejects_nul_and_ascii_controls(self):
        bad_names = ["Bad\x00Name", "Bad\tName", "Bad\x01Name", "Bad\x7fName", "Bad\nName"]
        for bad_name in bad_names:
            with self.subTest(name=repr(bad_name)):
                path = write_registry_file(self, registry_payload(en={"name": bad_name}))
                with self.assertRaisesRegex(catalog_l10n.L10nError, "control character"):
                    catalog_l10n.load_registry(path)

    def test_tag_rejects_nul_and_ascii_controls(self):
        bad_tags = [["Bad\x00Tag"], ["Bad\tTag"], ["Bad\x7fTag"], ["Bad\rTag"]]
        for tags in bad_tags:
            with self.subTest(tags=tags):
                path = write_registry_file(self, registry_payload(en={"tags": tags}))
                with self.assertRaisesRegex(catalog_l10n.L10nError, "control character"):
                    catalog_l10n.load_registry(path)

    def test_description_rejects_nul_and_controls_except_newline(self):
        bad_descriptions = ["Line\x00break", "Line\tbreak", "Line\rbreak",
                            "Line\x01break", "Line\x7fbreak"]
        for bad_description in bad_descriptions:
            with self.subTest(description=repr(bad_description)):
                path = write_registry_file(
                    self, registry_payload(en={"description": bad_description}))
                with self.assertRaisesRegex(catalog_l10n.L10nError, "control character"):
                    catalog_l10n.load_registry(path)

    def test_description_allows_newline_and_preserves_it(self):
        description = "First line\nSecond line"
        path = write_registry_file(self, registry_payload(en={"description": description}))
        loaded = catalog_l10n.load_registry(path)
        self.assertEqual(loaded["demo"]["en"]["description"], description)

    def test_real_registry_contains_no_forbidden_control_characters(self):
        registry = catalog_l10n.load_registry()
        self.assertTrue(registry)
        for extension_id, translations in registry.items():
            for lang, text in translations.items():
                self.assertNotRegex(text["name"], r"[\x00-\x1f\x7f]", (extension_id, lang))
                # Newline (0x0a) is allowed in descriptions; every other C0 control is not.
                self.assertNotRegex(text["description"], r"[\x00-\x09\x0b-\x1f\x7f]",
                                    (extension_id, lang))
                for tag in text.get("tags", []):
                    self.assertNotRegex(tag, r"[\x00-\x1f\x7f]", (extension_id, lang, tag))


def market_entry(extension_id="routing-demo", *, tags=None, with_release=False):
    entry = {
        "manifest": {"manifest_version": 1, "id": extension_id, "name": "Routing",
                    "version": "1.0.0"},
        "packages": [package()],
    }
    if tags is not None:
        # Marketplace tags are a top-level entry field; release objects cannot carry them.
        entry["tags"] = tags
    if with_release:
        entry["releases"] = [{
            "manifest": {"manifest_version": 1, "id": extension_id, "name": "Routing",
                         "version": "2.0.0",
                         "engines": {"persona": ">=202601010000"}},
            "packages": [package()],
        }]
    return entry


def market_body(entries):
    body = {
        "market_version": 1,
        "name": "Synthetic market",
        "description": "fixture",
        "signing_key": catalog.APPROVED_PUBLIC_KEY,
        "extensions": entries,
    }
    # Validate every fixture against the signed catalog schema before the helper under test runs.
    catalog.validate_payload(body)
    return body


class MarketTagRoutingTests(unittest.TestCase):
    def test_plain_entry_uses_top_level_tags(self):
        body = market_body([market_entry("plain-demo", tags=["plain-tag"])])
        self.assertEqual(catalog_l10n.market_tagged_ids(body), {"plain-demo"})

    def test_compatibility_release_entry_uses_top_level_tags(self):
        # Regression: tags live on the top-level entry even though l10n is routed to releases[0].
        body = market_body([market_entry("release-demo", tags=["release-tag"],
                                         with_release=True)])
        self.assertEqual(catalog_l10n.market_tagged_ids(body), {"release-demo"})

    def test_release_entry_without_top_level_tags_is_untagged(self):
        # releases[0] permits only manifest/packages/optional l10n, so it cannot declare tags.
        body = market_body([market_entry("release-demo", with_release=True)])
        self.assertEqual(catalog_l10n.market_tagged_ids(body), set())

    def test_mixed_entries_collect_top_level_ids(self):
        body = market_body([
            market_entry("plain-demo", tags=["plain-tag"]),
            market_entry("release-demo", tags=["release-tag"], with_release=True),
            market_entry("untagged-demo"),
        ])
        self.assertEqual(catalog_l10n.market_tagged_ids(body),
                         {"plain-demo", "release-demo"})

    def test_invalid_manifest_id_is_not_added(self):
        # The id must be a valid extension id string before it enters the tagged set.
        body = {"extensions": [{"manifest": {"id": "Not Valid!"}, "tags": ["x"]}]}
        self.assertEqual(catalog_l10n.market_tagged_ids(body), set())

    def test_check_recognizes_tags_on_catalog_only_release_entry(self):
        # Transition window: the source directory was deleted but the signed catalog still lists the
        # entry with top-level tags. Real coverage/tag checks must not report it as untagged.
        extension_id = "release-demo"
        body = market_body([market_entry(extension_id, tags=["release-tag"],
                                         with_release=True)])
        registry = {extension_id: {
            "en": {"name": "Release", "description": "Short copy.", "tags": ["Release"]},
            "ja": {"name": "リリース", "description": "短い説明。", "tags": ["リリース"]},
        }}
        fake_catalog = mock.Mock(exists=lambda: True)
        with mock.patch.object(catalog_l10n.catalog, "CATALOG", fake_catalog), \
                mock.patch.object(catalog_l10n.catalog, "verified",
                                  return_value=(b"{}", body)), \
                mock.patch.object(catalog_l10n, "load_registry", return_value=registry), \
                mock.patch.object(manifests, "ids", return_value=[]), \
                mock.patch.object(manifests, "tags", return_value=[]):
            self.assertEqual(catalog_l10n.check(), 0)


class MalformedMarketStructureTests(unittest.TestCase):
    registry = {"demo": {"en": {"name": "Demo", "description": "Short copy."},
                         "ja": {"name": "デモ", "description": "短い説明。"}}}

    bad_bodies = [
        None,
        [],
        "not-an-object",
        42,
        {"extensions": "not-an-array"},
        {"extensions": [42]},
        {"extensions": [{"manifest": "not-an-object"}]},
        {"extensions": [{"manifest": {"id": "demo"}, "releases": []}]},
        {"extensions": [{"manifest": {"id": "demo"}, "releases": {}}]},
        {"extensions": [{"manifest": {"id": "demo"}, "releases": ["not-an-object"]}]},
    ]

    def test_diff_apply_and_tagged_ids_reject_malformed_structure(self):
        for body in self.bad_bodies:
            with self.subTest(body=body):
                with self.assertRaises(catalog_l10n.L10nError):
                    catalog_l10n.catalog_diff_ids(self.registry, body)
                with self.assertRaises(catalog_l10n.L10nError):
                    catalog_l10n.apply(body, self.registry)
                with self.assertRaises(catalog_l10n.L10nError):
                    catalog_l10n.market_tagged_ids(body)

    def test_well_formed_body_is_accepted_by_helpers(self):
        body = plain_body()
        # plain_body declares top-level tags, which the plain-entry slot reads.
        self.assertEqual(catalog_l10n.market_tagged_ids(body), {"demo"})
        self.assertEqual(catalog_l10n.catalog_diff_ids(self.registry, body), ["demo"])


class StrictComparisonTests(unittest.TestCase):
    @staticmethod
    def registry(name_value=True):
        return {"demo": {
            "en": {"name": name_value, "description": "English short copy."},
            "ja": {"name": "デモ", "description": "日本語の短い説明。"}}}

    def test_bool_and_int_values_are_distinct_via_canonical_json(self):
        # Python equality treats True == 1, but canonical JSON keeps the two JSON types apart.
        body = plain_body()
        body["extensions"][0]["l10n"] = {
            "en": {"name": 1, "description": "English short copy."},
            "ja": {"name": "デモ", "description": "日本語の短い説明。"},
        }
        self.assertEqual(catalog_l10n.catalog_diff_ids(self.registry(True), body), ["demo"])
        catalog_l10n.apply(body, self.registry(True))
        self.assertEqual(catalog_l10n.catalog_diff_ids(self.registry(True), body), [])

    def test_non_object_current_l10n_is_drift(self):
        for value in (None, [], "text", 17):
            with self.subTest(value=value):
                body = plain_body()
                body["extensions"][0]["l10n"] = value
                self.assertEqual(
                    catalog_l10n.catalog_diff_ids(self.registry(), body), ["demo"])

    def test_unserializable_current_l10n_is_drift(self):
        body = plain_body()
        body["extensions"][0]["l10n"] = {
            "en": {"name": float("nan"), "description": "English short copy."},
            "ja": {"name": "デモ", "description": "日本語の短い説明。"},
        }
        self.assertEqual(catalog_l10n.catalog_diff_ids(self.registry(), body), ["demo"])

    def test_release_slot_non_object_l10n_is_drift(self):
        body = plain_body()
        body["extensions"][0]["releases"] = [{
            "manifest": {"manifest_version": 1, "id": "demo", "name": "Demo",
                         "version": "2.0.0"},
            "packages": [package()],
            "l10n": ["not-an-object"],
        }]
        self.assertEqual(catalog_l10n.catalog_diff_ids(self.registry(), body), ["demo"])


class TagCoverageTypeDefenseTests(unittest.TestCase):
    tagged = {"en": {"name": "Demo", "description": "Short copy.", "tags": ["Demo"]},
              "ja": {"name": "デモ", "description": "短い説明。", "tags": ["デモ"]}}

    def test_registry_must_be_an_object(self):
        for bad_registry in ([], None, "not-an-object", 7):
            with self.subTest(registry=bad_registry):
                with self.assertRaisesRegex(catalog_l10n.L10nError,
                                            "registry must be an object"):
                    catalog_l10n.check_tag_coverage(bad_registry, ["demo"])

    def test_translations_value_must_be_an_object(self):
        for bad_translations in (["en"], "not-an-object", 7):
            with self.subTest(translations=bad_translations):
                with self.assertRaisesRegex(catalog_l10n.L10nError,
                                            "translations must be an object"):
                    catalog_l10n.check_tag_coverage({"demo": bad_translations}, ["demo"])
                with self.assertRaisesRegex(catalog_l10n.L10nError,
                                            "translations must be an object"):
                    catalog_l10n.check_tag_coverage({"demo": bad_translations}, [], ["demo"])

    def test_language_value_must_be_an_object(self):
        registry = {"demo": {"en": "not-an-object", "ja": self.tagged["ja"]}}
        with self.assertRaisesRegex(catalog_l10n.L10nError,
                                    "demo: en translation must be an object"):
            catalog_l10n.check_tag_coverage(registry, ["demo"])

    def test_missing_language_still_reports_missing_tags(self):
        registry = {"demo": {"en": self.tagged["en"]}}
        with self.assertRaisesRegex(catalog_l10n.L10nError,
                                    r"missing localized tags for: demo \(ja\)"):
            catalog_l10n.check_tag_coverage(registry, ["demo"])


if __name__ == "__main__":
    unittest.main()
