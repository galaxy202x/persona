#!/usr/bin/env python3
"""Tests for persona_backup.py (docs/operations/hub-backup.md)."""
from __future__ import annotations

import configparser
import contextlib
import datetime
import fcntl
import importlib.util
import io
import json
import os
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
if os.name == "nt":
    raise unittest.SkipTest("persona_backup.py is a Linux operator tool (systemd user units, fcntl locks)")
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(ROOT / "scripts" / "test"))
import fake_exe  # noqa: E402
import persona_backup as pb  # noqa: E402


def load_registry():
    """RUNTIME_PATH_SPECS, the runtime path registry docs/operations/runtime-layout.md is generated from."""
    spec = importlib.util.spec_from_file_location("persona_webdev_registry", ROOT / "server/internal/update/webdev.py")
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module.RUNTIME_PATH_SPECS


REGISTRY = load_registry()


class ClassificationTests(unittest.TestCase):
    """Every registered runtime path is classified, with the registry's own path and scope."""

    def test_every_registered_path_is_classified(self):
        registered = {spec.purpose_key for spec in REGISTRY}
        missing = sorted(registered - set(pb.CLASSIFICATION))
        stale = sorted(set(pb.CLASSIFICATION) - registered)
        self.assertEqual(missing, [], "classify these new runtime paths in persona_backup.CLASSIFICATION "
                                      "(KEEP, or a Skip with a reason): " + ", ".join(missing))
        self.assertEqual(stale, [], "these keys are no longer registered; remove them: " + ", ".join(stale))

    def test_skips_name_the_registered_path_and_scope(self):
        by_key = {spec.purpose_key: spec for spec in REGISTRY}
        for key, value in pb.CLASSIFICATION.items():
            if isinstance(value, pb.Skip):
                with self.subTest(key=key):
                    self.assertEqual(value.path, by_key[key].path)
                    self.assertEqual(value.scope, by_key[key].scope)
            else:
                self.assertEqual(value, pb.KEEP, key)

    def test_owner_data_and_keys_are_kept(self):
        for key in ("hub_config", "hub_secret_key", "previous_secret_key", "pending_secret_key", "hub_tls",
                    "docker_db_password", "local_managers", "knowledge_base", "uploads", "assistant_workspace",
                    "extensions", "user_skills", "personas", "published_artifacts", "health_workspace"):
            self.assertEqual(pb.CLASSIFICATION[key], pb.KEEP, key)

    def test_meeting_audio_never_enters_a_backup(self):
        self.assertEqual(pb.CLASSIFICATION["meeting_audio"].reason, pb.PRIVACY)

    def test_kept_paths_hidden_by_a_skipped_glob_are_taken_back(self):
        kept = [spec.path for spec in REGISTRY if pb.CLASSIFICATION[spec.purpose_key] == pb.KEEP
                and spec.scope == "runtime"]
        skipped = [s for s in pb.skip_specs() if s.scope == "runtime"]
        same_depth = sorted({k.rstrip("/") for k in kept for s in skipped if pb.glob_matches(s.path, k)})
        self.assertEqual(same_depth, sorted(pb.KEPT_UNDER_SKIPPED_GLOBS))
        # A "!" line cannot take back a path inside an excluded directory: restic never descends into it.
        for k in kept:
            parts = k.rstrip("/").split("/")
            for s in skipped:
                if s.path.endswith("/"):
                    depth = len(s.path.rstrip("/").split("/"))
                    if depth < len(parts):
                        self.assertFalse(pb.glob_matches(s.path, "/".join(parts[:depth])),
                                         f"{k} is kept but lies inside skipped {s.path}")


class ExcludePatternTests(unittest.TestCase):
    def test_snapshot_basename_only(self):
        home = Path("/h/.persona")
        patterns = pb.exclude_patterns(home, [])
        self.assertIn("stage1-snapshot.json.gz", patterns)
        directory = home / "extensions/demo/checkpoints"

        def excluded(path):
            return any(item.match(pattern) for item in (path, *path.parents) for pattern in patterns)

        self.assertTrue(excluded(directory / "stage1-snapshot.json.gz"))
        self.assertFalse(excluded(directory / "state.json"))
        self.assertFalse(excluded(directory / "stage1-snapshot.json.gz.old"))

    def test_patterns_are_anchored_at_their_roots(self):
        home, kb = Path("/h/.persona"), Path("/srv/kb")
        lines = pb.exclude_patterns(home, [kb])
        self.assertIn("/h/.persona/bin", lines)
        self.assertIn("/h/.persona/*.log", lines)
        self.assertIn("/h/.persona/.heavy-disk-pressure.json*", lines)
        self.assertIn("/h/.persona/extensions/machine-tools", lines)
        self.assertIn("/h/.persona/plugins/machine-tools", lines)
        self.assertIn("/h/.persona/managers/*/extensions/machine-tools", lines)
        self.assertIn("/h/.persona/managers/*/plugins/machine-tools", lines)
        self.assertIn("/h/.persona/managers/*/cache", lines)
        for name in ("bin", "run", "*.sock", "node-attach.*", "node-spool.jsonl*", "owner-lines.json*", "report-outbox",
                     "start-requests", "finished-terminal-tails"):
            self.assertIn(f"/h/.persona/managers/*/{name}", lines)
        self.assertIn("/srv/kb/.search", lines)
        self.assertIn("/srv/kb/recordings/*/attachments/audio", lines)
        self.assertIn("/srv/kb/.heavy-disk.lock", lines)
        self.assertNotIn("/h/.persona/.heavy-disk.lock", lines)
        self.assertNotIn("/h/.persona/.search", lines)
        self.assertEqual(lines[-1], "!/h/.persona/docker/db-password")
        self.assertIn("/h/.persona/docker/*", lines)


class FakeRestic:
    """A restic stand-in that records its arguments and selected environment, and prints a backup summary."""

    def __init__(self, root: Path):
        self.log = root / "restic.log"
        self.path = fake_exe.write(root / "restic", fake_exe.PYTHON + textwrap.dedent(f"""\
            import json, os, sys
            if sys.argv[1:] == ["version"]:
                print("restic 0.20.0 compiled with go on linux/amd64"); sys.exit(0)
            env = {{k: os.environ.get(k) for k in ("RESTIC_REPOSITORY", "RESTIC_PASSWORD_FILE", "PGPASSFILE", "PGHOST",
                   "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGSSLMODE", "AWS_ACCESS_KEY_ID",
                   "AWS_SECRET_ACCESS_KEY")}}
            extra = {{}}
            if "--exclude-file" in sys.argv:
                extra["exclude"] = open(sys.argv[sys.argv.index("--exclude-file") + 1]).read().splitlines()
            if os.environ.get("PGPASSFILE"):
                extra["pgpass"] = open(os.environ["PGPASSFILE"]).read()
                extra["pgpass_mode"] = oct(os.stat(os.environ["PGPASSFILE"]).st_mode & 0o777)
            with open({str(self.log)!r}, "a") as f:
                f.write(json.dumps({{"argv": sys.argv[1:], "env": env, **extra}}) + "\\n")
            if sys.argv[1] == "backup":
                print(json.dumps({{"message_type": "summary", "snapshot_id": "abc", "data_added": 10,
                                  "total_bytes_processed": 20, "total_files_processed": 3}}))
            if sys.argv[1] == "stats":
                print(json.dumps({{"total_size": 1000, "snapshots_count": 4}}))
            if "dump" in sys.argv:
                sys.stdout.write("PGDMP fake dump\\n")
            sys.exit(int(os.environ.get("FAKE_RESTIC_EXIT", "0")))
            """))

    def calls(self) -> list[dict]:
        if not self.log.exists():
            return []
        return [json.loads(line) for line in self.log.read_text().splitlines()]


class Install:
    """A temporary hub install: runtime home, configuration and a fake restic."""

    def __init__(self, root: Path, hub_json: dict | None = None, manager_json: dict | None = None,
                 offsite: str | None = None, config: dict | None = None):
        self.root = root
        self.home = root / "home"
        (self.home / "data").mkdir(parents=True)
        (self.home / "managers" / "assistant").mkdir(parents=True)
        (self.home / "hub.json").write_text(json.dumps(hub_json if hub_json is not None else {
            "database_url": "postgres://persona:p%40ss%3Aword@127.0.0.1:18661/persona?sslmode=disable"}))
        if manager_json is not None:
            (self.home / "managers" / "assistant" / "manager.json").write_text(json.dumps(manager_json))
        self.restic = FakeRestic(root)
        self.password = root / "pw"
        self.password.write_text("pw\n")
        self.password.chmod(0o600)
        raw = {"repository": "sftp:backup:/r", "password_file": str(self.password), "restic": str(self.restic.path),
               "persona_home": str(self.home), "state_dir": str(root / "state"), "lock_wait_minutes": 0.01}
        if offsite is not None:
            env = root / "offsite.env"
            env.write_text(offsite)
            env.chmod(0o600)
            raw["offsite_env_file"] = str(env)
        raw.update(config or {})
        self.config = root / "config.json"
        self.config.write_text(json.dumps(raw))
        self.config.chmod(0o600)

    def main(self, *argv: str) -> int:
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            return pb.main(["--config", str(self.config), *argv])

    def status(self) -> dict:
        return json.loads((self.root / "state" / "status.json").read_text())


class TempTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        patcher = mock.patch.dict(os.environ, {}, clear=False)
        patcher.start()
        self.addCleanup(patcher.stop)
        os.environ.pop("PERSONA_DATABASE_URL", None)

    def tearDown(self):
        self.tmp.cleanup()


class DatabaseTargetTests(TempTest):
    def test_manager_defaults_to_the_hub_database_name_with_suffix(self):
        inst = Install(self.root)
        targets = pb.database_targets(inst.home)
        self.assertEqual([part for part, _ in targets], ["hub", "manager"])
        self.assertEqual(pb.database_name(targets[1][1]), "persona_manager")
        self.assertIn("sslmode=disable", targets[1][1])

    def test_manager_json_name_and_url_win(self):
        inst = Install(self.root, manager_json={"database_name": "mgr"})
        self.assertEqual(pb.database_name(pb.database_targets(inst.home)[1][1]), "mgr")
        (inst.home / "managers" / "assistant" / "manager.json").write_text(
            json.dumps({"database_url": "postgres://m:x@127.0.0.1:5999/own"}))
        self.assertEqual(pb.database_targets(inst.home)[1][1], "postgres://m:x@127.0.0.1:5999/own")

    def test_environment_overrides_hub_json(self):
        inst = Install(self.root)
        os.environ["PERSONA_DATABASE_URL"] = "postgres://a:b@db.example:5432/other"
        self.assertEqual(pb.database_name(pb.database_targets(inst.home)[0][1]), "other")

    def test_external_manager_and_shared_database_are_refused(self):
        inst = Install(self.root, hub_json={"database_url": "postgres://a@h/p", "assistant": {"external": True}})
        with self.assertRaisesRegex(pb.BackupError, "hosted elsewhere"):
            pb.database_targets(inst.home)
        (inst.home / "hub.json").write_text(json.dumps({"database_url": "postgres://a@h/p"}))
        (inst.home / "managers" / "assistant" / "manager.json").write_text(json.dumps({"database_name": "p"}))
        with self.assertRaisesRegex(pb.BackupError, "share one database"):
            pb.database_targets(inst.home)

    def test_password_goes_to_a_private_file_only(self):
        env = pb.postgres_env("postgres://persona:p%40ss%3Aword@127.0.0.1:18661/persona?sslmode=require", self.root)
        self.assertNotIn("PGPASSWORD", env)
        self.assertEqual((env["PGHOST"], env["PGPORT"], env["PGUSER"], env["PGDATABASE"], env["PGSSLMODE"]),
                         ("127.0.0.1", "18661", "persona", "persona", "require"))
        passfile = Path(env["PGPASSFILE"])
        self.assertEqual(stat.S_IMODE(passfile.stat().st_mode), 0o600)
        self.assertEqual(passfile.read_text(), "*:*:*:persona:p@ss\\:word\n")

    def test_multi_host_urls_are_refused(self):
        with self.assertRaisesRegex(pb.BackupError, "several hosts"):
            pb.postgres_env("postgres://u:p@a:5432,b:5432/db", self.root)
        with self.assertRaisesRegex(pb.BackupError, "several hosts"):
            pb.postgres_env("postgres://u:p@/db?host=a,b", self.root)

    def test_query_credentials_are_not_double_unquoted(self):
        env = pb.postgres_env(
            "postgres://127.0.0.1:5432/persona?user=ops%2520u&password=sec%2520ret%253A1",
            self.root,
        )
        self.assertEqual(env["PGUSER"], "ops%20u")
        self.assertEqual(Path(env["PGPASSFILE"]).read_text(), "*:*:*:ops%20u:sec%20ret%3A1\n")

    def test_unix_socket_authority_host_is_decoded_with_case_preserved(self):
        env = pb.postgres_env("postgres://persona:pw@%2FVar%2FRun%2Fpostgresql:5433/persona", self.root)
        self.assertEqual((env["PGHOST"], env["PGPORT"], env["PGDATABASE"]), ("/Var/Run/postgresql", "5433", "persona"))
        ipv6_env = pb.postgres_env("postgres://persona:pw@[::1]:5434/persona", self.root)
        self.assertEqual((ipv6_env["PGHOST"], ipv6_env["PGPORT"]), ("::1", "5434"))
        inst = Install(self.root, hub_json={"database_url": "postgres://u:p@%2FVar%2FRun%2Fpg/persona"},
                       manager_json={"database_url": "postgres://u:p@%2Fvar%2Frun%2Fpg/persona"})
        self.assertEqual(len(pb.database_targets(inst.home)), 2)

    def test_with_database_and_pgpass_handle_special_database_names(self):
        derived = pb.with_database(
            "postgres://persona:pw@127.0.0.1:5432/persona?sslmode=disable&dbname=ignored",
            "team/mgr 100%#1?x",
        )
        self.assertEqual(pb.database_name(derived), "team/mgr 100%#1?x")
        self.assertIn("sslmode=disable", derived)
        env = pb.postgres_env(derived, self.root)
        self.assertEqual(env["PGDATABASE"], "team/mgr 100%#1?x")
        passfile = Path(env["PGPASSFILE"])
        self.assertEqual(passfile.parent, self.root)
        self.assertTrue(passfile.is_file())
        self.assertEqual(stat.S_IMODE(passfile.stat().st_mode), 0o600)
        self.assertEqual(passfile.read_text(), "*:*:*:persona:pw\n")
        other = pb.postgres_env("postgres://persona:pw@127.0.0.1:5432/a_b", self.root)
        slashed = pb.postgres_env("postgres://persona:pw@127.0.0.1:5432/a%2Fb", self.root)
        self.assertNotEqual(other["PGPASSFILE"], slashed["PGPASSFILE"])

    def test_empty_database_name_and_normalized_shared_database_are_refused(self):
        inst = Install(self.root, hub_json={"database_url": "postgres://persona:pw@127.0.0.1:5432/"})
        with self.assertRaisesRegex(pb.BackupError, "no database name"):
            pb.database_targets(inst.home)
        with self.assertRaisesRegex(pb.BackupError, "no database name"):
            pb.postgres_env("postgres://persona:pw@127.0.0.1:5432/", self.root)
        for bad_port_url in (
            "postgres://persona:pw@127.0.0.1:0/persona",
            "postgres://persona:pw@127.0.0.1/persona?port=abc",
            "postgres://persona:pw@127.0.0.1/persona?port=70000",
        ):
            with self.assertRaisesRegex(pb.BackupError, "invalid port"):
                pb.postgres_env(bad_port_url, self.root)
        (inst.home / "hub.json").write_text(
            json.dumps({"database_url": "postgres://hubuser:pw@DB.Example:5432/persona"}))
        (inst.home / "managers" / "assistant" / "manager.json").write_text(
            json.dumps({"database_url": "postgres://mgruser:other@db.example/persona"}))
        with self.assertRaisesRegex(pb.BackupError, "share one database"):
            pb.database_targets(inst.home)
        (inst.home / "managers" / "assistant" / "manager.json").write_text(
            json.dumps({"database_url": "postgres://mgruser:other@/persona?host=db.example&port=5432"}))
        with self.assertRaisesRegex(pb.BackupError, "share one database"):
            pb.database_targets(inst.home)

    def test_knowledge_base_follows_kb_dir(self):
        inst = Install(self.root, manager_json={"kb_dir": "kb"})
        self.assertEqual(pb.knowledge_roots(inst.home), [inst.home / "managers" / "assistant" / "kb"])
        external = self.root / "elsewhere"
        external.mkdir()
        (inst.home / "managers" / "assistant" / "manager.json").write_text(json.dumps({"kb_dir": str(external)}))
        cfg = pb.load_config(inst.config)
        self.assertEqual(pb.backup_paths(cfg), [inst.home, external])


class ConfigTests(TempTest):
    def test_secret_files_must_be_private(self):
        inst = Install(self.root)
        inst.password.chmod(0o640)
        with self.assertRaisesRegex(pb.BackupError, "readable by others"):
            pb.load_config(inst.config)
        inst.password.chmod(0o600)
        inst.config.chmod(0o644)
        with self.assertRaisesRegex(pb.BackupError, "readable by others"):
            pb.load_config(inst.config)

    def test_retention_must_be_positive_whole_numbers(self):
        inst = Install(self.root, config={"retention": {"hourly": 0}})
        with self.assertRaisesRegex(pb.BackupError, "positive"):
            pb.load_config(inst.config)

    def test_defaults(self):
        cfg = pb.load_config(Install(self.root).config)
        self.assertEqual(cfg.retention, {"hourly": 24, "daily": 14, "weekly": 8, "monthly": 6})
        self.assertEqual(cfg.dr_retention, {"daily": 7, "weekly": 4})
        self.assertEqual(cfg.host, "persona-hub")

    def test_offsite_is_off_without_an_endpoint(self):
        inst = Install(self.root, offsite="S3_ENDPOINT=\nS3_BUCKET=\n")
        self.assertIsNone(pb.load_offsite(pb.load_config(inst.config)))

    def test_offsite_repository_comes_from_the_settings_file(self):
        inst = Install(self.root, offsite=textwrap.dedent("""\
            # comment
            S3_ENDPOINT=https://objects.example.com/
            S3_BUCKET=bucket
            S3_PREFIX=/persona-hub/
            S3_REGION=auto
            export AWS_ACCESS_KEY_ID="AKEXAMPLE1"
            AWS_SECRET_ACCESS_KEY='secretexample'
            """))
        offsite = pb.load_offsite(pb.load_config(inst.config))
        self.assertEqual(offsite.repository, "s3:https://objects.example.com/bucket/persona-hub")
        self.assertEqual(offsite.options, ("-o", "s3.region=auto"))
        self.assertEqual(offsite.env, {"AWS_ACCESS_KEY_ID": "AKEXAMPLE1", "AWS_SECRET_ACCESS_KEY": "secretexample"})
        self.assertEqual(offsite.password_file, inst.password)

    def test_offsite_needs_bucket_and_keys(self):
        inst = Install(self.root, offsite="S3_ENDPOINT=https://objects.example.com\nS3_BUCKET=b\n")
        with self.assertRaisesRegex(pb.BackupError, "AWS_ACCESS_KEY_ID"):
            pb.load_offsite(pb.load_config(inst.config))


class CommandTests(TempTest):
    def test_run_streams_both_databases_and_the_files(self):
        inst = Install(self.root)
        self.assertEqual(inst.main("run"), 0)
        calls = inst.restic.calls()
        self.assertEqual(len(calls), 3)
        hub, manager, files = calls
        for call, part in ((hub, "hub"), (manager, "manager")):
            argv = call["argv"]
            self.assertEqual(argv[0], "backup")
            self.assertIn("--stdin-from-command", argv)
            self.assertEqual(argv[argv.index("--stdin-filename") + 1], f"{part}.pgdump")
            self.assertEqual(argv[argv.index("--") + 1:],
                             ["pg_dump", "--format=custom", "--compress=0", "--no-owner", "--no-acl", "--no-password"])
            self.assertEqual(call["env"]["RESTIC_REPOSITORY"], "sftp:backup:/r")
            self.assertIsNone(call["env"]["PGPASSWORD"])
            self.assertEqual(call["pgpass"], "*:*:*:persona:p@ss\\:word\n")
            self.assertEqual(call["pgpass_mode"], "0o600")
        self.assertEqual(hub["env"]["PGDATABASE"], "persona")
        self.assertEqual(manager["env"]["PGDATABASE"], "persona_manager")
        self.assertEqual(files["argv"][-1], str(inst.home))
        self.assertIsNone(files["env"]["PGPASSFILE"])
        self.assertIn(str(inst.home / "bin"), files["exclude"])
        status = inst.status()["run"]
        self.assertEqual(status["last_result"], "ok")
        self.assertEqual(status["details"]["files"]["total_files_processed"], 3)
        self.assertEqual(list((self.root / "state" / "tmp").iterdir()), [], "the password files are removed")

    def test_dry_run_records_nothing(self):
        inst = Install(self.root)
        self.assertEqual(inst.main("run", "--dry-run"), 0)
        self.assertEqual(inst.restic.calls(), [])
        self.assertFalse((self.root / "state" / "status.json").exists())

    def test_partial_file_backup_still_counts(self):
        inst = Install(self.root)
        with mock.patch.dict(os.environ, {"FAKE_RESTIC_EXIT": "3"}):
            # Database backups fail on exit 3 (only a file backup may skip unreadable files).
            self.assertEqual(inst.main("run"), 1)
        status = inst.status()["run"]
        self.assertEqual(status["last_result"], "failed")
        self.assertIn("database hub", status["last_error"])
        self.assertNotIn("files:", status["last_error"])

    def test_failures_are_counted_and_status_reports_them(self):
        inst = Install(self.root)
        with mock.patch.dict(os.environ, {"FAKE_RESTIC_EXIT": "1"}):
            self.assertEqual(inst.main("run"), 1)
            self.assertEqual(inst.main("run"), 1)
        self.assertEqual(inst.status()["run"]["consecutive_failures"], 2)
        self.assertEqual(inst.main("status"), 1)
        self.assertEqual(inst.main("run"), 0)
        self.assertEqual(inst.status()["run"]["consecutive_failures"], 0)
        self.assertEqual(inst.main("status"), 0)

    def test_recorded_holds_command_lock_while_writing_status(self):
        inst = Install(self.root)
        real_record = pb.record
        lock_held = []

        def probe_record(cfg, command, started, error, details=None, skipped=False):
            fd = os.open(cfg.state_dir / "lock", os.O_RDWR)
            try:
                try:
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    lock_held.append((command, True))
                else:
                    fcntl.flock(fd, fcntl.LOCK_UN)
                    lock_held.append((command, False))
            finally:
                os.close(fd)
            return real_record(cfg, command, started, error, details, skipped=skipped)

        with mock.patch.object(pb, "record", side_effect=probe_record):
            self.assertEqual(inst.main("run"), 0)
            self.assertEqual(inst.main("copy-offsite"), 0)
            with mock.patch.dict(os.environ, {"FAKE_RESTIC_EXIT": "1"}):
                self.assertEqual(inst.main("run"), 1)

        self.assertEqual(lock_held, [("run", True), ("copy-offsite", True), ("run", True)])

    def test_prune_applies_both_policies(self):
        inst = Install(self.root)
        self.assertEqual(inst.main("prune"), 0)
        argvs = [c["argv"] for c in inst.restic.calls()]
        self.assertEqual([a[0] for a in argvs], ["forget", "forget", "prune", "stats"])
        self.assertEqual(argvs[0][argvs[0].index("--keep-hourly") + 1], "24")
        self.assertIn("persona-files", argvs[0])
        self.assertIn("host,tags", argvs[0])
        self.assertEqual(argvs[1][argvs[1].index("--keep-daily") + 1], "7")
        self.assertIn("persona-dr", argvs[1])

    def test_copy_offsite_is_skipped_until_configured(self):
        inst = Install(self.root, offsite="S3_ENDPOINT=\n")
        self.assertEqual(inst.main("copy-offsite"), 0)
        self.assertEqual(inst.restic.calls(), [])
        self.assertEqual(inst.status()["copy-offsite"]["last_result"], "skipped")

    def test_copy_offsite_copies_then_applies_retention_there(self):
        inst = Install(self.root, offsite="S3_ENDPOINT=https://objects.example.com\nS3_BUCKET=b\n"
                                          "S3_REGION=auto\nAWS_ACCESS_KEY_ID=AKEXAMPLE1\n"
                                          "AWS_SECRET_ACCESS_KEY=secretexample\n")
        self.assertEqual(inst.main("copy-offsite"), 0)
        calls = inst.restic.calls()
        self.assertEqual([c["argv"][2] for c in calls], ["copy", "forget", "forget", "prune", "stats"])
        copy = calls[0]
        self.assertEqual(copy["argv"][:2], ["-o", "s3.region=auto"])
        self.assertEqual(copy["argv"][copy["argv"].index("--from-repo") + 1], "sftp:backup:/r")
        self.assertEqual(copy["env"]["RESTIC_REPOSITORY"], "s3:https://objects.example.com/b")
        self.assertEqual(copy["env"]["AWS_ACCESS_KEY_ID"], "AKEXAMPLE1")

    def test_offsite_secrets_are_redacted_from_errors(self):
        inst = Install(self.root, offsite="S3_ENDPOINT=https://objects.example.com\nS3_BUCKET=b\n"
                                          "AWS_ACCESS_KEY_ID=AKEXAMPLE1\nAWS_SECRET_ACCESS_KEY=secretexample\n")
        cfg = pb.load_config(inst.config)
        runner = pb.Runner(cfg, pb.load_offsite(cfg))
        self.assertEqual(runner.redact("bad key AKEXAMPLE1 / secretexample"), "bad key <redacted> / <redacted>")

    def test_dr_daily_needs_a_private_key_file(self):
        inst = Install(self.root)
        self.assertEqual(inst.main("dr-daily"), 1)
        self.assertIn("dr_key_file", inst.status()["dr-daily"]["last_error"])

    def test_old_restic_is_refused(self):
        inst = Install(self.root)
        fake_exe.write(self.root / "restic", fake_exe.PYTHON + "print('restic 0.16.4 compiled with go')\n")
        self.assertEqual(inst.main("run"), 1)
        self.assertIn("too old", inst.status()["run"]["last_error"])

    def test_record_drill_needs_dr_verify(self):
        inst = Install(self.root)
        self.assertEqual(inst.main("drill", "--record-drill"), 1)

    def test_drill_offsite_restores_from_the_copy(self):
        pg_restore = fake_exe.write(self.root / "pg_restore", fake_exe.PYTHON + "import sys\nsys.stdin.buffer.read()\n")
        inst = Install(self.root, offsite="S3_ENDPOINT=https://objects.example.com\nS3_BUCKET=b\n"
                                          "S3_REGION=auto\nAWS_ACCESS_KEY_ID=AKEXAMPLE1\n"
                                          "AWS_SECRET_ACCESS_KEY=secretexample\n",
                       config={"pg_restore": str(pg_restore)})
        self.assertEqual(inst.main("drill", "--offsite", "--no-files"), 0)
        dumps = [c for c in inst.restic.calls() if "dump" in c["argv"]]
        self.assertEqual([c["argv"][-1] for c in dumps], ["/hub.pgdump", "/manager.pgdump"])
        for call in dumps:
            self.assertEqual(call["argv"][:2], ["-o", "s3.region=auto"])
            self.assertEqual(call["env"]["RESTIC_REPOSITORY"], "s3:https://objects.example.com/b")
        details = inst.status()["drill"]["details"]
        self.assertEqual(details["repository"], "offsite")
        self.assertEqual(details["hub_dump_bytes"], len("PGDMP fake dump\n"))

    def test_drill_reads_the_primary_repository_by_default(self):
        pg_restore = fake_exe.write(self.root / "pg_restore", fake_exe.PYTHON + "import sys\nsys.stdin.buffer.read()\n")
        inst = Install(self.root, config={"pg_restore": str(pg_restore)})
        self.assertEqual(inst.main("drill", "--no-files"), 0)
        self.assertEqual({c["env"]["RESTIC_REPOSITORY"] for c in inst.restic.calls() if "dump" in c["argv"]},
                         {"sftp:backup:/r"})
        self.assertEqual(inst.status()["drill"]["details"]["repository"], "primary")

    def test_drill_offsite_needs_the_copy_configured(self):
        inst = Install(self.root, offsite="S3_ENDPOINT=\n")
        self.assertEqual(inst.main("drill", "--offsite", "--no-files"), 1)
        self.assertIn("not configured", inst.status()["drill"]["last_error"])
        self.assertEqual([c for c in inst.restic.calls() if c["argv"] != ["version"]], [])

    OFFSITE = ("S3_ENDPOINT=https://objects.example.com\nS3_BUCKET=b\nS3_REGION=auto\n"
               "AWS_ACCESS_KEY_ID=AKEXAMPLE1\nAWS_SECRET_ACCESS_KEY=secretexample\n")

    def test_check_reads_the_primary_repository_then_the_copy(self):
        inst = Install(self.root, offsite=self.OFFSITE)
        self.assertEqual(inst.main("check"), 0)
        checks = [c for c in inst.restic.calls() if "check" in c["argv"]]
        self.assertEqual([c["env"]["RESTIC_REPOSITORY"] for c in checks],
                         ["sftp:backup:/r", "s3:https://objects.example.com/b"])
        self.assertTrue(all("--read-data-subset=5%" in c["argv"] for c in checks))
        status = inst.status()
        self.assertEqual((status["check"]["last_result"], status["check-offsite"]["last_result"]), ("ok", "ok"))

    def test_check_skips_the_copy_until_configured(self):
        inst = Install(self.root)
        self.assertEqual(inst.main("check"), 0)
        self.assertEqual(len([c for c in inst.restic.calls() if "check" in c["argv"]]), 1)
        self.assertEqual(inst.status()["check-offsite"]["last_result"], "skipped")
        self.assertEqual(inst.main("check", "--offsite"), 1)

    def test_one_failed_check_of_the_copy_is_a_problem(self):
        inst = Install(self.root, offsite=self.OFFSITE)
        self.assertEqual(inst.main("check", "--offsite"), 0)
        os.environ["FAKE_RESTIC_EXIT"] = "1"
        self.assertEqual(inst.main("check", "--offsite"), 1)
        problems = pb.status_problems(inst.status(), 3, datetime.datetime.now(datetime.timezone.utc))
        self.assertTrue(any(p.startswith("the last check-offsite failed: ") for p in problems), problems)


class StatusTests(unittest.TestCase):
    NOW = datetime.datetime(2026, 12, 20, 12, 0, tzinfo=datetime.timezone.utc)

    def test_stale_and_never_run(self):
        self.assertEqual(pb.status_problems({}, 3, self.NOW), ["the hourly backup has never succeeded"])
        stale = {"run": {"last_success": "2026-12-20T08:00:00Z"}}
        self.assertIn("4.0 hours ago", pb.status_problems(stale, 3, self.NOW)[0])
        fresh = {"run": {"last_success": "2026-12-20T11:30:00Z"}}
        self.assertEqual(pb.status_problems(fresh, 3, self.NOW), [])

    def test_one_failure_counts_only_for_checks_and_drills(self):
        once = {"last_result": "failed", "consecutive_failures": 1, "last_error": "pack 1a2b does not exist"}
        status = {"run": {"last_success": "2026-12-20T11:30:00Z"}, "prune": dict(once), "drill": dict(once)}
        self.assertEqual(pb.status_problems(status, 3, self.NOW), ["the last drill failed: pack 1a2b does not exist"])
        status["prune"]["consecutive_failures"] = 2
        self.assertIn("prune failed 2 times in a row", pb.status_problems(status, 3, self.NOW))

    def test_malformed_status_fields_do_not_crash_status_problems_or_record(self):
        corrupt = {
            "run": {"last_success": "not-a-timestamp", "consecutive_failures": "oops"},
            "prune": {"last_result": "failed", "consecutive_failures": True},
        }
        problems = pb.status_problems(corrupt, 3, self.NOW)
        self.assertTrue(any("invalid" in p or "never succeeded" in p for p in problems), problems)
        self.assertFalse(any("prune failed" in p for p in problems), problems)

        non_dict_run = {"run": "corrupt"}
        self.assertEqual(pb.status_problems(non_dict_run, 3, self.NOW), ["the hourly backup has never succeeded"])

        with tempfile.TemporaryDirectory() as tmp:
            inst = Install(Path(tmp))
            cfg = pb.load_config(inst.config)
            cfg.state_dir.mkdir(parents=True, exist_ok=True)
            (cfg.state_dir / "status.json").write_text(json.dumps(corrupt))
            pb.record(cfg, "run", 0.0, "boom")
            updated = pb.read_status(cfg)
            self.assertEqual(updated["run"]["consecutive_failures"], 1)

    def test_write_status_cleans_temp_file_on_replace_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            inst = Install(Path(tmp))
            cfg = pb.load_config(inst.config)
            with mock.patch.object(pb.os, "replace", side_effect=OSError("replace denied")):
                with self.assertRaises(OSError):
                    pb.write_status(cfg, {"run": {"last_result": "ok"}})
            leftovers = [p.name for p in cfg.state_dir.iterdir() if p.name.startswith(".status-")]
            self.assertEqual(leftovers, [])

    def test_check_dump_terminates_restic_dump_when_pg_restore_fails_to_spawn(self):
        with tempfile.TemporaryDirectory() as tmp:
            inst = Install(Path(tmp))
            cfg = pb.load_config(inst.config)
            runner = pb.Runner(cfg)

            class FakeProc:
                def __init__(self):
                    self.stdout = mock.MagicMock()
                    self.terminated = False
                    self.waited = False

                def poll(self):
                    return None if not self.waited else -15

                def terminate(self):
                    self.terminated = True

                def kill(self):
                    self.terminated = True

                def wait(self, timeout=None):
                    self.waited = True
                    return -15

            fake_dump = FakeProc()
            calls = {"n": 0}

            def fake_popen(*args, **kwargs):
                calls["n"] += 1
                if calls["n"] == 1:
                    return fake_dump
                raise FileNotFoundError("pg_restore not found")

            with mock.patch.object(pb.subprocess, "Popen", side_effect=fake_popen):
                with self.assertRaises(pb.BackupError):
                    pb.check_dump(cfg, runner, "hub")

            self.assertTrue(fake_dump.terminated)
            self.assertTrue(fake_dump.waited)
            fake_dump.stdout.close.assert_called()


class UnitTests(unittest.TestCase):
    """The systemd units run subcommands the script has, from the installed location the docs give."""

    def test_units_call_existing_subcommands(self):
        commands = set(pb.COMMANDS)
        services = sorted(HERE.glob("persona-backup*.service"))
        self.assertEqual(len(services), 4)
        for service in services:
            parser = configparser.ConfigParser(strict=False, interpolation=None)
            parser.optionxform = str
            parser.read(service)
            exec_start = parser["Service"]["ExecStart"].split()
            self.assertEqual(exec_start[1], "%h/.local/lib/persona-backup/persona_backup.py", service.name)
            self.assertIn(exec_start[2], commands, service.name)
            self.assertEqual(parser["Service"]["UMask"], "0077")
            timer = service.with_suffix(".timer")
            self.assertTrue(timer.exists(), timer.name)
            timer_parser = configparser.ConfigParser(strict=False, interpolation=None)
            timer_parser.optionxform = str
            timer_parser.read(timer)
            self.assertEqual(timer_parser["Timer"]["Unit"], service.name)

    def test_help_runs(self):
        proc = subprocess.run([sys.executable, str(HERE / "persona_backup.py"), "--help"], capture_output=True,
                              text=True)
        self.assertEqual(proc.returncode, 0)
        self.assertIn("copy-offsite", proc.stdout)


class LowPriorityWrapperTests(unittest.TestCase):
    """Outside systemd, heavy I/O commands are automatically wrapped with ionice -c3 nice -n 19 when available."""

    def test_wraps_outside_systemd_when_both_tools_exist(self):
        which_map = {"ionice": "/usr/bin/ionice", "nice": "/usr/bin/nice"}
        with mock.patch.object(pb.shutil, "which", side_effect=which_map.get):
            for cmd in (
                ["pg_dump", "--format=custom"],
                ["pg_basebackup", "-D", "/tmp/base"],
                ["tar", "-cf", "out.tar", "data"],
                ["gzip", "-c", "dump.sql"],
            ):
                with self.subTest(cmd=cmd[0]):
                    self.assertEqual(
                        pb.wrap_low_priority(cmd, env={}),
                        ["/usr/bin/ionice", "-c3", "/usr/bin/nice", "-n", "19", *cmd],
                    )

    def test_skips_wrapping_inside_systemd_scope(self):
        which_map = {"ionice": "/usr/bin/ionice", "nice": "/usr/bin/nice"}
        with mock.patch.object(pb.shutil, "which", side_effect=which_map.get):
            cmd = ["pg_dump", "--format=custom"]
            self.assertEqual(pb.wrap_low_priority(cmd, env={"INVOCATION_ID": "abc123"}), cmd)

    def test_gracefully_degrades_when_tools_are_missing(self):
        cmd = ["pg_dump", "--format=custom"]
        with mock.patch.object(pb.shutil, "which", side_effect={"nice": "/usr/bin/nice"}.get):
            self.assertEqual(pb.wrap_low_priority(cmd, env={}), ["/usr/bin/nice", "-n", "19", *cmd])
        with mock.patch.object(pb.shutil, "which", side_effect={"ionice": "/usr/bin/ionice"}.get):
            self.assertEqual(pb.wrap_low_priority(cmd, env={}), ["/usr/bin/ionice", "-c3", *cmd])
        with mock.patch.object(pb.shutil, "which", return_value=None):
            self.assertEqual(pb.wrap_low_priority(cmd, env={}), cmd)

    def test_preserves_existing_ionice_or_nice_wrapper_without_double_wrapping(self):
        which_map = {"ionice": "/usr/bin/ionice", "nice": "/usr/bin/nice"}
        with mock.patch.object(pb.shutil, "which", side_effect=which_map.get):
            for already in (
                ["ionice", "-c2", "-n7", "pg_dump"],
                ["/usr/bin/nice", "-n", "10", "gzip"],
            ):
                self.assertEqual(pb.wrap_low_priority(already, env={}), already)

    def test_runner_args_applies_low_priority_outside_systemd(self):
        with tempfile.TemporaryDirectory() as tmp:
            inst = Install(Path(tmp))
            cfg = pb.load_config(inst.config)
            runner = pb.Runner(cfg)
            which_map = {"ionice": "/usr/bin/ionice", "nice": "/usr/bin/nice"}
            with mock.patch.object(pb.shutil, "which", side_effect=which_map.get), \
                 mock.patch.dict(os.environ, {}, clear=True):
                self.assertEqual(
                    runner.args("backup", "--json"),
                    ["/usr/bin/ionice", "-c3", "/usr/bin/nice", "-n", "19", cfg.restic, "backup", "--json"],
                )
            with mock.patch.object(pb.shutil, "which", side_effect=which_map.get), \
                 mock.patch.dict(os.environ, {"INVOCATION_ID": "unit-scope"}, clear=True):
                self.assertEqual(runner.args("backup", "--json"), [cfg.restic, "backup", "--json"])


if __name__ == "__main__":
    unittest.main()
