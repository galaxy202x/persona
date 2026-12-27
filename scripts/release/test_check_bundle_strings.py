#!/usr/bin/env python3
"""Regression tests for scripts/release/check_bundle_strings.py."""
import io
import plistlib
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_bundle_strings  # noqa: E402


def _write_plist(path: Path, payload) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(plistlib.dumps(payload, fmt=plistlib.FMT_XML))


def _fake_plutil(cmd, **kwargs):
    assert cmd[:4] == ["plutil", "-convert", "xml1", "-o"]
    return subprocess.CompletedProcess(cmd, 0, stdout=Path(cmd[-1]).read_bytes(), stderr=b"")


class CheckBundleStringsTest(unittest.TestCase):
    def test_walks_nested_watch_app_watch_extension_and_extensions_dir(self):
        with tempfile.TemporaryDirectory() as tmp:
            app = Path(tmp) / "Persona.app"
            _write_plist(app / "Info.plist", {"NSFaceIDUsageDescription": "Unlock Persona with Face ID."})
            watch_app = app / "Watch" / "PersonaWatch.app"
            _write_plist(watch_app / "Info.plist", {"NSMicrophoneUsageDescription": "Record voice notes."})
            watch_ext = watch_app / "PlugIns" / "WatchWidgets.appex"
            _write_plist(watch_ext / "Info.plist", {"NSCameraUsageDescription": "NSCameraUsageDescription"})
            ext = app / "Extensions" / "Extra.appex"
            _write_plist(ext / "Info.plist", {"NSContactsUsageDescription": "   "})

            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=_fake_plutil):
                buf = io.StringIO()
                with redirect_stdout(buf):
                    rc = check_bundle_strings.main(app)

            self.assertEqual(rc, 1, buf.getvalue())
            self.assertIn("WatchWidgets.appex", buf.getvalue())
            self.assertIn("Extra.appex", buf.getvalue())

    def test_rejects_non_string_values_in_info_plist_strings(self):
        with tempfile.TemporaryDirectory() as tmp:
            app = Path(tmp) / "Persona.app"
            _write_plist(app / "Info.plist", {"NSFaceIDUsageDescription": "Unlock Persona with Face ID."})
            _write_plist(
                app / "en.lproj" / "InfoPlist.strings",
                {
                    "NSFaceIDUsageDescription": ["unexpected-list"],
                    "NSCameraUsageDescription": 123,
                    "NSMicrophoneUsageDescription": True,
                },
            )

            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=_fake_plutil):
                problems = check_bundle_strings.check(app)

            self.assertEqual(len(problems), 3, problems)

    def test_rejects_whitespace_padded_placeholder_keys(self):
        with tempfile.TemporaryDirectory() as tmp:
            app = Path(tmp) / "Persona.app"
            _write_plist(app / "Info.plist", {"NSFaceIDUsageDescription": " NSFaceIDUsageDescription\n"})
            _write_plist(
                app / "en.lproj" / "InfoPlist.strings",
                {"NSCameraUsageDescription": "NSCameraUsageDescription "},
            )

            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=_fake_plutil):
                problems = check_bundle_strings.check(app)

            self.assertEqual(len(problems), 2, problems)

    def test_handles_non_dict_plist_roots_without_crashing(self):
        with tempfile.TemporaryDirectory() as tmp:
            app = Path(tmp) / "Persona.app"
            _write_plist(app / "Info.plist", ["not-a-dict"])
            problems = check_bundle_strings.check(app)
            self.assertEqual(len(problems), 1)
            self.assertIn("not a dictionary", problems[0])

            _write_plist(app / "Info.plist", {"NSFaceIDUsageDescription": "Unlock Persona with Face ID."})
            _write_plist(app / "en.lproj" / "InfoPlist.strings", ["not-a-dict"])
            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=_fake_plutil):
                problems = check_bundle_strings.check(app)
            self.assertEqual(len(problems), 1)
            self.assertIn("not a dictionary", problems[0])

    def test_load_strings_passes_timeout_to_plutil(self):
        with tempfile.TemporaryDirectory() as tmp:
            strings_path = Path(tmp) / "InfoPlist.strings"
            _write_plist(strings_path, {"NSFaceIDUsageDescription": "Unlock Persona."})
            seen_kwargs = {}

            def record(cmd, **kwargs):
                seen_kwargs.update(kwargs)
                return _fake_plutil(cmd, **kwargs)

            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=record):
                loaded = check_bundle_strings.load_strings(strings_path)

            self.assertEqual(loaded, {"NSFaceIDUsageDescription": "Unlock Persona."})
            self.assertIsNotNone(seen_kwargs.get("timeout"))
            self.assertGreater(seen_kwargs["timeout"], 0)

    def test_valid_ios_and_macos_bundles_pass(self):
        with tempfile.TemporaryDirectory() as tmp:
            app = Path(tmp) / "Persona.app"
            _write_plist(app / "Contents" / "Info.plist", {"NSFaceIDUsageDescription": "Unlock Persona."})
            _write_plist(
                app / "Contents" / "Resources" / "en.lproj" / "InfoPlist.strings",
                {"NSFaceIDUsageDescription": "Unlock Persona."},
            )
            ext = app / "Contents" / "PlugIns" / "Share.appex"
            _write_plist(ext / "Contents" / "Info.plist", {"NSPhotoLibraryUsageDescription": "Share photos."})

            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=_fake_plutil):
                buf = io.StringIO()
                with redirect_stdout(buf):
                    rc = check_bundle_strings.main(app)

            self.assertEqual(rc, 0, buf.getvalue())

    def test_reports_plutil_and_parse_errors_and_continues_remaining_locales(self):
        with tempfile.TemporaryDirectory() as tmp:
            app = Path(tmp) / "Persona.app"
            _write_plist(app / "Info.plist", {"NSFaceIDUsageDescription": "Unlock Persona."})
            (app / "de.lproj").mkdir(parents=True)
            (app / "de.lproj" / "InfoPlist.strings").write_bytes(b'<?xml version="1.0"?><plist><dict>')
            (app / "en.lproj").mkdir(parents=True)
            (app / "en.lproj" / "InfoPlist.strings").write_bytes(b"corrupt")
            (app / "es.lproj").mkdir(parents=True)
            (app / "es.lproj" / "InfoPlist.strings").write_bytes(b"corrupt-stdout")
            (app / "fr.lproj").mkdir(parents=True)
            (app / "fr.lproj" / "InfoPlist.strings").write_bytes(b"slow")
            (app / "it.lproj").mkdir(parents=True)
            (app / "it.lproj" / "InfoPlist.strings").write_bytes(b"oserr")
            _write_plist(
                app / "ja.lproj" / "InfoPlist.strings",
                {"NSCameraUsageDescription": "NSCameraUsageDescription"},
            )

            def flaky_plutil(cmd, **kwargs):
                target = Path(cmd[-1])
                locale = target.parent.name
                if locale == "en.lproj":
                    raise subprocess.CalledProcessError(
                        1, cmd, output=b"", stderr=b"Unexpected character at line 1\n"
                    )
                if locale == "es.lproj":
                    raise subprocess.CalledProcessError(
                        1, cmd, output=b"es.lproj/InfoPlist.strings: Old-style plist parser: missing semicolon\n", stderr=b""
                    )
                if locale == "fr.lproj":
                    raise subprocess.TimeoutExpired(cmd, 60)
                if locale == "it.lproj":
                    raise FileNotFoundError("plutil not found")
                return _fake_plutil(cmd, **kwargs)

            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=flaky_plutil):
                problems = check_bundle_strings.check(app)

            self.assertEqual(len(problems), 6, problems)
            joined = "\n".join(problems)
            self.assertIn("de.lproj/InfoPlist.strings:", joined)
            self.assertIn("en.lproj/InfoPlist.strings: Unexpected character at line 1", joined)
            self.assertIn("es.lproj/InfoPlist.strings: es.lproj/InfoPlist.strings: Old-style plist parser", joined)
            self.assertIn("fr.lproj/InfoPlist.strings:", joined)
            self.assertIn("it.lproj/InfoPlist.strings: plutil not found", joined)
            self.assertIn("ja.lproj/InfoPlist.strings: NSCameraUsageDescription", joined)

    def test_reports_missing_and_corrupt_info_plist_without_crashing(self):
        with tempfile.TemporaryDirectory() as tmp:
            app = Path(tmp) / "Persona.app"
            app.mkdir(parents=True)
            (app / "Info.plist").write_bytes(b'<?xml version="1.0"?><plist><dict>')
            _write_plist(
                app / "en.lproj" / "InfoPlist.strings",
                {"NSMicrophoneUsageDescription": "NSMicrophoneUsageDescription"},
            )
            missing_ext = app / "PlugIns" / "Missing.appex"
            missing_ext.mkdir(parents=True)
            bad_ext = app / "PlugIns" / "Bad.appex"
            bad_ext.mkdir(parents=True)
            (bad_ext / "Info.plist").write_bytes(b"not-a-valid-plist")
            ok_ext = app / "PlugIns" / "Placeholder.appex"
            _write_plist(ok_ext / "Info.plist", {"NSCameraUsageDescription": "NSCameraUsageDescription"})

            with mock.patch.object(check_bundle_strings.subprocess, "run", side_effect=_fake_plutil):
                buf = io.StringIO()
                with redirect_stdout(buf):
                    rc = check_bundle_strings.main(app)

            out = buf.getvalue()
            self.assertEqual(rc, 1, out)
            self.assertIn("Persona.app Info.plist:", out)
            self.assertIn("Persona.app en.lproj/InfoPlist.strings: NSMicrophoneUsageDescription", out)
            self.assertIn("Missing.appex Info.plist:", out)
            self.assertIn("Bad.appex Info.plist:", out)
            self.assertIn("Placeholder.appex Info.plist: NSCameraUsageDescription", out)


if __name__ == "__main__":
    unittest.main()
