#!/usr/bin/env python3
"""Embedded Ed25519 conversion, byte preservation and fail-closed signing tests."""
import importlib.util
import inspect
import json
import os
import pathlib
import subprocess
import sys
import unittest
from unittest import mock

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import catalog
from test_support import CatalogFixture, isolated_environ

spec = importlib.util.spec_from_file_location("sign_index", pathlib.Path(__file__).with_name("sign-index.py"))
sign_index = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sign_index)


class SigningTests(CatalogFixture, unittest.TestCase):
    def setUp(self):
        super().setUp()
        self.body["generation"] = {"repository": catalog.SOURCE_REPOSITORY, "repository_id": catalog.SOURCE_REPOSITORY_ID,
                                   "base_catalog_hash": "sha256:" + "1" * 64, "source_commit": "1" * 40,
                                   "source_inventory_hash": "sha256:" + "2" * 64, "mode": "versions"}
        self.write_signed(self.body)

    def test_new_signature_requires_signed_provenance(self):
        self.body.pop("generation")
        self.payload_path.write_bytes(catalog.encode(self.body))
        with mock.patch.dict(os.environ, isolated_environ(EXTENSION_MARKET_SIGNING_KEY=self.key.read_text()), clear=True):
            with self.assertRaisesRegex(ValueError, "provenance"):
                sign_index.sign(self.payload_path, self.directory / "new.json")

    def test_provenance_cannot_be_changed_without_resigning(self):
        wrapper = catalog.loads(self.catalog_path.read_bytes())
        body = catalog.loads(wrapper["payload"])
        body["generation"]["base_catalog_hash"] = "sha256:" + "3" * 64
        wrapper["payload"] = catalog.encode(body).decode()
        self.catalog_path.write_bytes(catalog.encode(wrapper))
        with self.assertRaises(ValueError):
            catalog.verified(self.catalog_path)

    def test_untrusted_sidecar_provenance_is_rejected(self):
        wrapper = catalog.loads(self.catalog_path.read_bytes())
        wrapper["generation"] = self.body["generation"]
        self.catalog_path.write_bytes(catalog.encode(wrapper))
        with self.assertRaisesRegex(ValueError, "envelope"):
            catalog.verified(self.catalog_path)

    def test_raw_unicode_crlf_and_whitespace_survive_conversion(self):
        body = dict(self.body, name="Synthetic ☃")
        payload = json.dumps(body, ensure_ascii=False, indent=3).encode() + b"\r\n\n"
        signature = self.signature(payload)
        legacy = self.directory / "legacy.json"
        legacy.write_bytes(payload)
        sig_path = self.directory / "legacy.sig"
        sig_path.write_bytes(catalog.encode(signature))
        public = self.directory / "public"
        public.write_text(self.public)
        with mock.patch.dict(os.environ, isolated_environ(), clear=True):
            sign_index.convert_legacy(legacy, sig_path, public, self.catalog_path)
        actual, result = catalog.verified(self.catalog_path)
        self.assertEqual(actual, payload)
        self.assertEqual(result, body)
        self.assertEqual(catalog.loads(self.catalog_path.read_bytes())["signatures"], [signature])

    def test_outer_json_format_is_not_signed(self):
        wrapper = catalog.loads(self.catalog_path.read_bytes())
        self.catalog_path.write_text(json.dumps(wrapper, indent=5, ensure_ascii=True))
        self.assertEqual(catalog.verified(self.catalog_path)[1], self.body)

    def test_payload_mutation_fails(self):
        wrapper = catalog.loads(self.catalog_path.read_bytes())
        wrapper["payload"] += " "
        self.catalog_path.write_bytes(catalog.encode(wrapper))
        with self.assertRaises(ValueError):
            catalog.verified(self.catalog_path)

    def test_missing_empty_and_wrong_signatures_fail(self):
        original = catalog.loads(self.catalog_path.read_bytes())
        for signatures in (None, [], [{}], [{"alg": "rsa"}], [original["signatures"][0]] * 2):
            wrapper = dict(original, signatures=signatures)
            self.catalog_path.write_bytes(catalog.encode(wrapper))
            with self.assertRaises((ValueError, TypeError)):
                catalog.verified(self.catalog_path)

    def test_wrong_key_and_bad_base64_fail(self):
        original = catalog.loads(self.catalog_path.read_bytes())
        for change in ({"key_id": "0" * 16}, {"sig": "bad!"}, {"sig": 42}, {"sig": "AA=="}):
            wrapper = dict(original, signatures=[dict(original["signatures"][0], **change)])
            self.catalog_path.write_bytes(catalog.encode(wrapper))
            with self.assertRaises((ValueError, TypeError)):
                catalog.verified(self.catalog_path)

    def test_without_secret_fails_without_output(self):
        output = self.directory / "new.json"
        with mock.patch.dict(os.environ, isolated_environ(), clear=True):
            with self.assertRaisesRegex(ValueError, "required"):
                sign_index.sign(self.payload_path, output)
        self.assertFalse(output.exists())

    def test_wrong_private_key_fails_without_output(self):
        other = self.directory / "other.pem"
        catalog.openssl("genpkey", "-algorithm", "ed25519", "-out", other)
        output = self.directory / "new.json"
        with mock.patch.dict(os.environ, isolated_environ(EXTENSION_MARKET_SIGNING_KEY=other.read_text()), clear=True):
            with self.assertRaisesRegex(ValueError, "private key"):
                sign_index.sign(self.payload_path, output)
        self.assertFalse(output.exists())

    def test_signs_raw_payload_with_existing_synthetic_key(self):
        output = self.directory / "new.json"
        with mock.patch.dict(os.environ, isolated_environ(EXTENSION_MARKET_SIGNING_KEY=self.key.read_text()), clear=True):
            sign_index.sign(self.payload_path, output)
        self.assertEqual(catalog.verified(output)[0], self.payload_path.read_bytes())

    def test_signing_uses_the_trusted_compatibility_baseline(self):
        prior, _ = catalog.verified(self.catalog_path)
        current = dict(self.entry["manifest"], version="2.0.0", engines={"persona": ">=202611250000"})
        self.entry["releases"] = [{"manifest": current, "packages": self.entry["packages"]}]
        inventory = [dict(catalog.entry_inventory(self.entry), manifest=current)]
        self.body["generation"].update(base_catalog_hash=catalog.payload_hash(prior),
                                       source_inventory_hash=catalog.inventory_hash(inventory))
        sha = self.body["generation"]["source_commit"]
        output = self.directory / "new.json"
        payload = json.dumps(self.body, ensure_ascii=False, indent=3).encode() + b"\r\n"
        self.payload_path.write_bytes(payload)
        with mock.patch.object(sign_index.index, "git"), \
             mock.patch.object(sign_index.index, "tree_inventory", return_value=inventory), \
             mock.patch.object(sign_index.index, "tree_catalog", return_value=(prior, [])), \
             mock.patch.dict(os.environ, isolated_environ(EXTENSION_MARKET_SIGNING_KEY=self.key.read_text()), clear=True):
            sign_index.sign(self.payload_path, output, sha)
            actual, body = catalog.verified(output)
            self.assertEqual(actual, payload)
            self.assertEqual(body["extensions"], [self.entry])
            self.entry["packages"] = [dict(self.entry["packages"][0], url="https://example.com/changed.tar.gz")]
            self.payload_path.write_bytes(catalog.encode(self.body))
            with self.assertRaisesRegex(ValueError, "compatibility release differs"):
                sign_index.sign(self.payload_path, output, sha)
            self.assertEqual(catalog.verified(output)[0], payload)

    def monorepo_candidate(self, base_path):
        prior_payload, _ = catalog.verified(base_path)
        inventory = [catalog.entry_inventory(self.entry)]
        self.body["generation"].update(
            base_catalog_hash=catalog.payload_hash(prior_payload),
            source_inventory_hash=catalog.inventory_hash(inventory),
        )
        self.payload_path.write_bytes(catalog.encode(self.body))
        return inventory

    def signing_environment(self):
        return mock.patch.dict(
            os.environ,
            isolated_environ(EXTENSION_MARKET_SIGNING_KEY=self.key.read_text()),
            clear=True,
        )

    def test_monorepo_base_catalog_verifies_without_a_tracked_catalog(self):
        base = self.directory / "distribution.json"
        base.write_bytes(self.catalog_path.read_bytes())
        inventory = self.monorepo_candidate(base)
        output = self.directory / "monorepo-signed.json"
        with mock.patch.object(sign_index.index, "git") as git, \
             mock.patch.object(sign_index.index, "tree_inventory", return_value=inventory), \
             self.signing_environment():
            sign_index.sign(self.payload_path, output, "1" * 40, base_catalog=base)
        git.assert_called_once_with("merge-base", "--is-ancestor", "1" * 40, "1" * 40)
        self.assertEqual(catalog.verified(output)[0], self.payload_path.read_bytes())

    def test_unsigned_base_catalog_fails_closed(self):
        base = self.directory / "distribution.json"
        base.write_bytes(self.catalog_path.read_bytes())
        self.monorepo_candidate(base)
        base.write_bytes(catalog.verified(self.catalog_path)[0])
        with mock.patch.object(sign_index.index, "git"), \
             mock.patch.object(sign_index.index, "tree_inventory",
                               return_value=[catalog.entry_inventory(self.entry)]), \
             self.signing_environment():
            with self.assertRaisesRegex(ValueError, "single signed envelope"):
                sign_index.sign(self.payload_path, self.directory / "bad.json", "1" * 40,
                                base_catalog=base)

    def test_tampered_base_catalog_hash_fails_closed(self):
        base = self.directory / "distribution.json"
        base.write_bytes(self.catalog_path.read_bytes())
        self.monorepo_candidate(base)
        self.body["generation"]["base_catalog_hash"] = "sha256:" + "3" * 64
        self.payload_path.write_bytes(catalog.encode(self.body))
        with mock.patch.object(sign_index.index, "git"), \
             mock.patch.object(sign_index.index, "tree_inventory",
                               return_value=[catalog.entry_inventory(self.entry)]), \
             self.signing_environment():
            with self.assertRaisesRegex(ValueError, "does not match generation base"):
                sign_index.sign(self.payload_path, self.directory / "bad.json", "1" * 40,
                                base_catalog=base)

    def test_stale_source_inventory_fails_closed_with_base_catalog(self):
        base = self.directory / "distribution.json"
        base.write_bytes(self.catalog_path.read_bytes())
        self.monorepo_candidate(base)
        with mock.patch.object(sign_index.index, "git"), \
             mock.patch.object(sign_index.index, "tree_inventory", return_value=[]), \
             self.signing_environment():
            with self.assertRaisesRegex(ValueError, "inventory is stale"):
                sign_index.sign(self.payload_path, self.directory / "bad.json", "1" * 40,
                                base_catalog=base)

    def test_base_catalog_does_not_relax_icon_commit_binding(self):
        self.entry["icon"] = "assets/icon.png"
        self.entry["icon_url"] = catalog.icon_url("demo", "assets/icon.png", "2" * 40)
        base = self.directory / "distribution.json"
        base.write_bytes(self.catalog_path.read_bytes())
        inventory = self.monorepo_candidate(base)
        with mock.patch.object(sign_index.index, "git"), \
             mock.patch.object(sign_index.index, "tree_inventory", return_value=inventory), \
             self.signing_environment():
            with self.assertRaisesRegex(ValueError, "icon_url differs"):
                sign_index.sign(self.payload_path, self.directory / "bad.json", "1" * 40,
                                base_catalog=base)

    def test_actions_empty_secret_fails_closed(self):
        output = self.directory / "actions.json"
        for secret in ("", " \n\t"):
            with mock.patch.dict(os.environ, isolated_environ(EXTENSION_MARKET_SIGNING_KEY=secret), clear=True):
                with self.assertRaisesRegex(ValueError, "required"):
                    sign_index.sign(self.payload_path, output)
        self.assertFalse(output.exists())

    def test_legacy_bad_signature_does_not_replace_source(self):
        payload = self.payload_path.read_bytes()
        source = self.directory / "legacy.json"
        source.write_bytes(payload)
        sig_path = self.directory / "legacy.sig"
        sig_path.write_bytes(catalog.encode(dict(self.signature(payload), key_id="0" * 16)))
        public = self.directory / "public"
        public.write_text(self.public)
        with self.assertRaises(ValueError):
            sign_index.convert_legacy(source, sig_path, public, source)
        self.assertEqual(source.read_bytes(), payload)

    def test_market_version_bool_is_not_accepted_as_integer(self):
        for value in (True, False, 1.0, "1"):
            with self.subTest(value=value):
                with self.assertRaisesRegex(ValueError, "unsupported catalog payload"):
                    catalog.validate_payload(dict(self.body, market_version=value))
        self.assertEqual(catalog.validate_payload(dict(self.body)), self.body)

    def test_download_count_fields_reject_bool_and_keep_plain_ints(self):
        for field in ("downloads", "downloads_7d"):
            with self.subTest(field=field, value=True):
                entry = dict(self.entry)
                entry[field] = True
                with self.assertRaisesRegex(ValueError, field + " must be a nonnegative integer"):
                    catalog.validate_payload(dict(self.body, extensions=[entry]))
            with self.subTest(field=field, value=-1):
                entry = dict(self.entry)
                entry[field] = -1
                with self.assertRaisesRegex(ValueError, field + " must be a nonnegative integer"):
                    catalog.validate_payload(dict(self.body, extensions=[entry]))
            entry = dict(self.entry)
            entry[field] = 123
            catalog.validate_payload(dict(self.body, extensions=[entry]))

    def test_repository_id_rejects_bool_and_string(self):
        generation = dict(self.body["generation"])
        for value in (True, False, str(catalog.SOURCE_REPOSITORY_ID), 1.0):
            with self.subTest(value=value):
                generation["repository_id"] = value
                with self.assertRaisesRegex(ValueError, "repository identity"):
                    catalog.validate_generation(generation)
        for repository, repository_id in catalog.CATALOG_REPOSITORIES:
            candidate = dict(generation, repository=repository, repository_id=repository_id)
            self.assertEqual(catalog.validate_generation(candidate), candidate)

    def test_signature_rejects_non_string_and_malformed_fields_without_type_error(self):
        payload = catalog.encode(self.body)
        valid = self.signature(payload)
        catalog.verify_signature(payload, valid)
        mutations = {
            "sig integer": {"sig": 123},
            "sig null": {"sig": None},
            "sig list": {"sig": []},
            "sig object": {"sig": {}},
            "sig empty": {"sig": ""},
            "key_id integer": {"key_id": 42},
            "key_id empty": {"key_id": ""},
            "unknown field": {"obsolete": "x"},
        }
        for label, change in mutations.items():
            with self.subTest(label=label):
                bad = dict(valid, **change)
                with self.assertRaises(ValueError) as caught:
                    catalog.verify_signature(payload, bad)
                self.assertNotIsInstance(caught.exception, TypeError)

    def test_signature_rejects_malformed_base64_with_clear_error(self):
        payload = catalog.encode(self.body)
        valid = self.signature(payload)
        for encoded in ("bad!", "!!!", "AA=="):
            with self.subTest(encoded=encoded):
                bad = dict(valid, sig=encoded)
                with self.assertRaises(ValueError) as caught:
                    catalog.verify_signature(payload, bad)
                self.assertNotIsInstance(caught.exception, TypeError)

    def test_public_key_rejects_non_string_and_malformed_base64(self):
        with self.assertRaisesRegex(ValueError, "Ed25519 public key"):
            catalog.public_raw(123)
        with self.assertRaisesRegex(ValueError, "valid base64"):
            catalog.public_raw("ed25519:!!!not-base64")
        payload = catalog.encode(self.body)
        valid = self.signature(payload)
        with self.assertRaises(ValueError):
            catalog.verify_signature(payload, valid, public_key=123)
        with self.assertRaisesRegex(ValueError, "valid base64"):
            catalog.verify_signature(payload, valid, public_key="ed25519:!!!not-base64")
        self.assertEqual(len(catalog.public_raw(self.public)), 32)

    def test_deeply_nested_json_is_rejected_with_a_bounded_error(self):
        nested = "[" * 200000 + "]" * 200000
        with self.assertRaisesRegex(ValueError, "nesting exceeds limit"):
            catalog.loads(nested)
        with self.assertRaisesRegex(ValueError, "nesting exceeds limit"):
            catalog.verified_data(nested)

    def test_loads_rejects_non_text_types_and_accepts_bytes(self):
        for value in (123, None, ["x"], {"x": 1}):
            with self.subTest(value=value):
                with self.assertRaisesRegex(ValueError, "text or bytes"):
                    catalog.loads(value)
        self.assertEqual(catalog.loads(b'{"ok": true}'), {"ok": True})
        self.assertEqual(catalog.loads(bytearray(b'{"ok": true}')), {"ok": True})

    def test_verified_data_rejects_non_bytes_or_string(self):
        for value in (123, None, [], {}, bytearray(b"{}")):
            with self.subTest(value=value):
                with self.assertRaisesRegex(ValueError, "UTF-8 text or bytes"):
                    catalog.verified_data(value)

    def test_verified_reads_are_bounded_by_the_catalog_limit(self):
        self.assertEqual(catalog.MAX_CATALOG_BYTES, 16 * 1024 * 1024)
        oversized = self.directory / "oversized.json"
        oversized.write_bytes(b"x" * 32)
        with mock.patch.object(catalog, "MAX_CATALOG_BYTES", 8):
            with self.assertRaisesRegex(ValueError, "maximum supported size"):
                catalog.verified(oversized)
        exact = self.directory / "exact-limit.json"
        exact.write_bytes(b"x" * 8)
        with mock.patch.object(catalog, "MAX_CATALOG_BYTES", 8):
            with self.assertRaises(ValueError) as caught:
                catalog.verified(exact)
        self.assertNotIn("maximum supported size", str(caught.exception))

    def test_openssl_process_errors_become_a_generic_value_error(self):
        timeout = subprocess.TimeoutExpired("openssl", 30)
        missing = FileNotFoundError(2, "no such file", "openssl")
        for side_effect in (timeout, missing):
            with self.subTest(side_effect=type(side_effect).__name__):
                with mock.patch.object(catalog.subprocess, "run", side_effect=side_effect):
                    with self.assertRaises(ValueError) as caught:
                        catalog.openssl("pkeyutl", "-verify")
                self.assertEqual(str(caught.exception), "OpenSSL operation failed: pkeyutl")
        completed = mock.Mock(returncode=1, stdout=b"", stderr=b"secret /tmp/key.pem path")
        with mock.patch.object(catalog.subprocess, "run", return_value=completed) as run_mock:
            with self.assertRaises(ValueError) as caught:
                catalog.openssl("pkeyutl", "-verify")
        self.assertEqual(run_mock.call_args.kwargs.get("stdin"), subprocess.DEVNULL)
        self.assertEqual(str(caught.exception), "OpenSSL operation failed: pkeyutl")
        self.assertNotIn("key.pem", str(caught.exception))
        self.assertNotIn("/tmp", str(caught.exception))

    # ------------------------------------------------------------------
    # Bounded input reads and atomic write-back hardening.
    # ------------------------------------------------------------------

    def _legacy_inputs(self, payload=None, sentinel=b"previous-output"):
        payload = self.payload_path.read_bytes() if payload is None else payload
        source = self.directory / "legacy-source.json"
        source.write_bytes(payload)
        signature = self.directory / "legacy-signature.sig"
        signature.write_bytes(catalog.encode(self.signature(payload)))
        public_key = self.directory / "legacy-public-key.pub"
        public_key.write_text(self.public)
        output = self.directory / "legacy-output.json"
        output.write_bytes(sentinel)
        return source, signature, public_key, output

    def _no_temporary_files(self):
        self.assertEqual(list(self.directory.glob(".sign-index-*.tmp")), [])

    def test_read_bounded_default_limit_matches_catalog_constant(self):
        default = inspect.signature(sign_index._read_bounded).parameters["limit"].default
        self.assertEqual(default, catalog.MAX_CATALOG_BYTES)

    def test_read_bounded_accepts_exact_limit_and_rejects_one_byte_over(self):
        within = self.directory / "within-limit.json"
        within.write_bytes(b"a" * 8)
        self.assertEqual(sign_index._read_bounded(within, 8), b"a" * 8)
        over = self.directory / "over-limit.json"
        over.write_bytes(b"a" * 9)
        with self.assertRaisesRegex(ValueError, "maximum supported size"):
            sign_index._read_bounded(over, 8)

    def test_read_bounded_reads_only_one_byte_past_the_limit(self):
        opened = mock.mock_open(read_data=b"x" * 9)
        with mock.patch.object(pathlib.Path, "open", opened):
            with self.assertRaisesRegex(ValueError, "maximum supported size"):
                sign_index._read_bounded("ignored-path", 8)
        opened.return_value.read.assert_called_once_with(9)

    def test_sign_rejects_oversized_payload_before_json_parsing(self):
        payload_path = self.directory / "oversized-payload.json"
        payload_path.write_bytes(b"x" * 64)
        output = self.directory / "oversized-signed.json"
        with mock.patch.object(catalog, "MAX_CATALOG_BYTES", 16), self.signing_environment():
            with self.assertRaisesRegex(ValueError, "maximum supported size"):
                sign_index.sign(payload_path, output)
        self.assertFalse(output.exists())
        self._no_temporary_files()

    def test_convert_legacy_rejects_oversized_source_signature_and_key(self):
        payload = self.payload_path.read_bytes()
        for target in ("source", "public_key", "signature"):
            with self.subTest(target=target):
                source, signature, public_key, output = self._legacy_inputs(payload)
                if target == "source":
                    source.write_bytes(b"x" * 64)
                    limit = 16
                elif target == "public_key":
                    public_key.write_bytes(b"k" * (len(payload) + 1))
                    limit = len(payload)
                else:
                    signature.write_bytes(b"y" * (len(payload) + 1))
                    limit = len(payload)
                before = output.read_bytes()
                with mock.patch.object(catalog, "MAX_CATALOG_BYTES", limit):
                    with self.assertRaisesRegex(ValueError, "maximum supported size"):
                        sign_index.convert_legacy(source, signature, public_key, output)
                self.assertEqual(output.read_bytes(), before)
                self._no_temporary_files()

    def test_sign_rejects_non_object_payload_without_attribute_error(self):
        for raw in (b"[]", b'"scalar"', b"42", b"null", b"true"):
            with self.subTest(raw=raw):
                payload_path = self.directory / "non-object-payload.json"
                payload_path.write_bytes(raw)
                output = self.directory / "non-object-signed.json"
                with self.signing_environment():
                    with self.assertRaisesRegex(ValueError, "JSON object"):
                        sign_index.sign(payload_path, output)
                self.assertFalse(output.exists())

    def test_convert_legacy_rejects_non_object_signature(self):
        payload = self.payload_path.read_bytes()
        source, signature, public_key, output = self._legacy_inputs(payload)
        signature.write_bytes(b"[]")
        with self.assertRaisesRegex(ValueError, "JSON object"):
            sign_index.convert_legacy(source, signature, public_key, output)
        self.assertEqual(output.read_bytes(), b"previous-output")
        self._no_temporary_files()

    def test_convert_legacy_rejects_non_object_payload_after_signature_check(self):
        raw = b"[]"
        source, signature, public_key, output = self._legacy_inputs(raw)
        with self.assertRaisesRegex(ValueError, "JSON object"):
            sign_index.convert_legacy(source, signature, public_key, output)
        self.assertEqual(output.read_bytes(), b"previous-output")
        self._no_temporary_files()

    def test_sign_signs_the_staged_validated_bytes_not_the_live_path(self):
        payload = self.payload_path.read_bytes()
        output = self.directory / "staged-signed.json"
        captured = {}
        real_openssl = catalog.openssl

        def spy(*args):
            if args[0] == "pkeyutl" and "-sign" in args:
                target = pathlib.Path(args[args.index("-in") + 1])
                captured["path"] = target
                captured["bytes"] = target.read_bytes()
                captured["mode"] = target.stat().st_mode & 0o777
                # Swap the source file after validation but before OpenSSL reads it.
                self.payload_path.write_bytes(b"mutated-after-validation")
            return real_openssl(*args)

        with mock.patch.object(sign_index.catalog, "openssl", side_effect=spy), \
                self.signing_environment():
            sign_index.sign(self.payload_path, output)

        self.assertEqual(captured["bytes"], payload)
        self.assertNotEqual(captured["path"], self.payload_path)
        self.assertEqual(captured["mode"], 0o600)
        self.assertFalse(captured["path"].exists())
        actual, _ = catalog.verified(output)
        self.assertEqual(actual, payload)
        self._no_temporary_files()

    def test_write_verified_atomic_replaces_output_and_removes_temporary_file(self):
        encoded = self.catalog_path.read_bytes()
        output = self.directory / "atomic-output.json"
        output.write_bytes(b"old-output")
        sign_index._write_verified_atomic(output, encoded)
        self.assertEqual(output.read_bytes(), encoded)
        catalog.verified(output)
        self.assertEqual(output.stat().st_mode & 0o777, 0o600)
        self._no_temporary_files()

    def test_write_verified_atomic_keeps_output_when_envelope_is_invalid(self):
        output = self.directory / "invalid-output.json"
        output.write_bytes(b"original-output")
        with self.assertRaises(ValueError):
            sign_index._write_verified_atomic(output, b"not-a-signed-envelope")
        self.assertEqual(output.read_bytes(), b"original-output")
        self._no_temporary_files()

    def test_write_verified_atomic_cleans_temp_when_replace_fails(self):
        encoded = self.catalog_path.read_bytes()
        output = self.directory / "replace-failed.json"
        output.write_bytes(b"original-output")
        with mock.patch.object(sign_index.os, "replace", side_effect=OSError("replace denied")):
            with self.assertRaises(OSError):
                sign_index._write_verified_atomic(output, encoded)
        self.assertEqual(output.read_bytes(), b"original-output")
        self._no_temporary_files()

    def test_both_commands_write_through_the_verified_atomic_helper(self):
        payload = self.payload_path.read_bytes()
        source, signature, public_key, legacy_output = self._legacy_inputs(payload)
        signed_output = self.directory / "helper-signed.json"
        calls = []
        real_writer = sign_index._write_verified_atomic

        def record(output_path, encoded):
            calls.append((pathlib.Path(output_path), encoded))
            return real_writer(output_path, encoded)

        with mock.patch.object(sign_index, "_write_verified_atomic", side_effect=record):
            sign_index.convert_legacy(source, signature, public_key, legacy_output)
            with self.signing_environment():
                sign_index.sign(self.payload_path, signed_output)

        self.assertEqual([item[0] for item in calls], [legacy_output, signed_output])
        for _, encoded in calls:
            catalog.verified_data(encoded)
        catalog.verified(legacy_output)
        catalog.verified(signed_output)


if __name__ == "__main__":
    unittest.main()
