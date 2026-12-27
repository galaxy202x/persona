import contextlib
import io
import json
from pathlib import Path
import re
import signal
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import upgrade_cutover_drill as drill


class UpgradeCutoverDrillTest(unittest.TestCase):
    def test_cli_defaults_and_binary_overrides(self):
        self.assertEqual(drill.parse_args([]).scenario, "all")
        args = drill.parse_args(["--scenario", "normal", "--from-bin", "previous", "--to-bin", "next",
                                 "--keep-on-fail"])
        self.assertEqual((args.from_bin, args.to_bin), (Path("previous"), Path("next")))
        self.assertTrue(args.keep_on_fail)

    def test_cli_rejects_live_target_inputs(self):
        for flag in ("--hub-url", "--database-url", "--persona-home"):
            with self.subTest(flag=flag), contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                drill.parse_args([flag, "unused"])

    def test_client_compat_builds_its_candidate_and_defaults_to_the_tag(self):
        scenario = ["--scenario", "client-compat"]
        self.assertIsNone(drill.parse_args(scenario).from_bin)
        self.assertEqual(drill.parse_args(scenario + ["--from-bin", "previous"]).from_bin, Path("previous"))
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            drill.parse_args(scenario + ["--to-bin", "candidate"])

    def test_protocol_3_takes_stable_binaries_and_builds_its_candidate(self):
        scenario = ["--scenario", "client-protocol-3"]
        args = drill.parse_args(scenario + ["--from-bin", "stable", "--bridge-bin", "bridge"])
        self.assertEqual((args.from_bin, args.bridge_bin), (Path("stable"), Path("bridge")))
        for bad in (scenario + ["--to-bin", "candidate"], ["--bridge-bin", "bridge"],
                    ["--scenario", "client-compat", "--bridge-bin", "bridge"]):
            with self.subTest(bad=bad), contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                drill.parse_args(bad)

    def test_protocol_3_uses_the_checkout_as_the_bridge_only_at_floor_2(self):
        class Building(Exception):
            """prepare got past its checks."""

        scenario = ["--scenario", "client-protocol-3"]
        supplied = scenario + ["--bridge-bin", "bridge"]
        for floor, argv, stops in ((0, scenario, True), (1, scenario, True), (2, scenario, False), (3, scenario, True),
                                   (0, supplied, False), (3, supplied, False)):
            expected = (drill.DrillError, f"client floor is {floor}.*--bridge-bin") if stops else (Building, "")
            with self.subTest(floor=floor, argv=argv), patch.object(drill, "client_floor", return_value=floor), \
                    patch.object(drill, "clean_environment", side_effect=Building), self.assertRaisesRegex(*expected):
                drill.prepare(Path("/drill"), drill.parse_args(argv), ("client-protocol-3",))

    def test_a_readmitted_app_is_recorded_once_its_new_protocol_is_saved(self):
        lab = drill.Lab.__new__(drill.Lab)
        saved = ["", '{"other": {"client_protocol": 2}}', '{"phone": {"client_protocol": 3}}',
                 '{"phone": {"client_protocol": 2}}']
        with patch.object(lab, "sql", side_effect=saved) as read, patch.object(drill.time, "sleep"):
            lab.wait_recorded({"id": "phone"}, 2)
        self.assertEqual(read.call_count, len(saved))

    def test_a_supplied_release_must_be_the_build_of_its_own_stable_tag(self):
        commit = "a" * 40

        def runner(version, detail="channel release, build 209901010000", tagged=commit):
            return lambda name, argv, **_: f"{version}\n{detail}\n" if name == "release-identity" else tagged + "\n"

        self.assertEqual(drill.stable_release(runner("0.27.0"), Path("personad"), commit),
                         drill.build_metadata("0.27.0", 209901010000, commit))
        for run in (runner("0.27.0-beta.1"), runner("0.27.0", "channel dev, build 209901010000"),
                    runner("0.27.0", tagged="b" * 40)):
            with self.assertRaises(drill.DrillError):
                drill.stable_release(run, Path("personad"), commit)

    def test_the_hub_accepts_the_app_version_that_the_drill_states(self):
        self.assertGreaterEqual(drill.CLIENT_PROTOCOL, drill.client_floor(), "raise CLIENT_PROTOCOL with the floor")

    def test_client_compat_says_at_once_that_its_bridge_refuses_clients(self):
        with patch.object(drill, "client_floor", return_value=2), \
                self.assertRaisesRegex(drill.DrillError, "refuses clients below protocol 2"):
            drill.prepare(Path("/drill"), drill.parse_args(["--scenario", "client-compat"]), ("client-compat",))

    def test_every_scenario_states_its_app_version(self):
        for scenario in (*drill.SCENARIOS, "history", *drill.CLIENT_FLOORS):
            with self.subTest(scenario=scenario):
                lab = drill.Lab.__new__(drill.Lab)
                lab.scenario, lab.token, lab.url = scenario, "token", "http://127.0.0.1:1"
                lab.root, lab.env = Path("/drill"), {}
                with patch.object(drill.HTTP, "open", side_effect=lambda *_, **__: io.BytesIO(b"{}")) as sent:
                    lab.api("/api/v1/health")
                    lab.api("/api/v1/health", protocol=1)
                stated = [call.args[0].get_header("X-persona-client-protocol") for call in sent.call_args_list]
                app = drill.CLIENT_FLOORS.get(scenario, drill.CLIENT_PROTOCOL)
                self.assertEqual(stated, [str(app), "1"])
                with patch.object(lab, "spawn") as spawned, patch.object(drill, "wait"):
                    lab.watch()
                self.assertIn(f"client_protocol={app}&", spawned.call_args.args[1][1])

    def test_a_release_may_add_its_client_floor_to_the_policy_and_nothing_else(self):
        self.assertTrue(drill.declares_policy({**drill.POLICY, "client": {"min_client_protocol": 2}}))
        self.assertTrue(drill.declares_policy(dict(drill.POLICY)))
        for other in (None, {}, {"client": {}}, {**drill.POLICY, "format": 2}, {**drill.POLICY, "extensions": True}):
            with self.subTest(other=other):
                self.assertFalse(drill.declares_policy(other))

    def test_bridge_notes_give_both_languages_the_rehearsed_command(self):
        notes = drill.bridge_notes("v1.2.3")
        self.assertTrue(notes.startswith("Using a version older than v1.2.3?"))
        self.assertIn("当前版本低于 v1.2.3", notes)  # i18n-ignore
        self.assertTrue(notes.endswith("bridge=https://github.com/nwverse/persona/releases/download/v1.2.3 && "
                                       + drill.INSTALL_COMMAND))
        self.assertNotRegex(notes, r"(?i)generation|cutoff|preflight|postgres|schema|vX\.Y\.Z|<!--")

    def test_history_rejects_binary_substitution(self):
        args = ["--scenario", "history"]
        self.assertEqual(drill.parse_args(args).scenario, "history")
        for flag in ("--from-bin", "--to-bin"):
            with self.subTest(flag=flag), contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                drill.parse_args(args + [flag, "unstamped"])

    def test_go_exit_zero_is_insufficient_for_the_release_gate(self):
        success = "--- PASS: suite (1s)\n    --- PASS: suite/chain (1s)\nPASS\n"
        drill.require_go_pass(success, ["suite", "suite/chain"])
        for bad in ("", "PASS\n", success.replace("/chain", "/other"), success.replace("PASS:", "SKIP:"),
                    "--- SKIP: another (0s)\n" + success, success + "FAIL\n"):
            with self.subTest(bad=bad), self.assertRaises(drill.DrillError):
                drill.require_go_pass(bad, ["suite", "suite/chain"])

    def test_client_overlay_only_replaces_protocol_declarations(self):
        source = drill.ROOT / "server/internal/proto/features_protocol.go"

        def constants(path):
            return dict(re.findall(r"^\s*(\w+)\s*=\s*(\d+)$", path.read_text(), re.MULTILINE))

        for floor, fixture in ((2, "protocol.go"), (3, "protocol3.go")):
            with self.subTest(floor=floor), tempfile.TemporaryDirectory() as directory:
                replacements = drill.read_json(drill.overlay(Path(directory), client=floor))["Replace"]
                self.assertEqual(replacements, {str(source): str(drill.FIXTURE / fixture)})
                self.assertEqual(constants(drill.FIXTURE / fixture), {**constants(source), "MinClientProtocol": str(floor)})

    def test_controlled_overlay_keeps_the_real_step_and_planner(self):
        internal = drill.ROOT / "server/internal"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            replacements = drill.read_json(drill.overlay(root))["Replace"]
            policy = root / "hub-preflight.json"
            self.assertEqual(drill.read_json(policy), drill.POLICY)
            expected = {
                "upgrade/hub-preflight.json": policy,
                "upgrade/hub_registry.go": drill.FIXTURE / "migration.go",
                "db/migration_window.go": drill.FIXTURE / "window.go",
                "db/migration_step_catalog.go": drill.FIXTURE / "steps.go",
            }
            for name in expected:
                self.assertTrue((internal / name).is_file(), name)
            expected["hub/cutover_drill_packages.go"] = drill.FIXTURE / "packages.go"
            for track in ("hub", "manager"):
                base = f"db/migrations/{track}/"
                expected[base + "20990101000000_upgrade_drill_layout.sql"] = drill.FIXTURE / "target.sql"
                expected[base + "20990101000001_drill_tail.sql"] = drill.FIXTURE / "tail.sql"
            self.assertEqual({str(Path(k).relative_to(internal)): Path(v) for k, v in replacements.items()}, expected)
            self.assertTrue(all(path.is_file() for path in expected.values()))

    def test_verified_release_must_match_compiled_candidate(self):
        declaration = {"protocol": 1, "min_app_build": 0, "min_client_protocol": 2, "hub_preflight": {"format": 1}}
        build = drill.build_metadata("v0.18.0", 209901010002, "a" * 40)

        def run(label, command, **kwargs):
            if label == "manifest-compat":
                drill.write_json(command[command.index("--out") + 1], published)
            if label == "export-compat":
                return json.dumps(declaration)

        for change in ({}, {"min_client_protocol": 0}, {"hub_preflight": {"format": 2}}):
            with self.subTest(change=change), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                (root / "compat").write_bytes(b"test candidate")
                published = {**declaration, **change}
                if change:
                    with self.assertRaisesRegex(drill.DrillError, "release and candidate differ"):
                        drill.release_manifest(root, run, "compat", build)
                else:
                    self.assertEqual(drill.release_manifest(root, run, "compat", build), declaration)

    def test_warning_requires_exact_impact_and_a_confirmation(self):
        row = {"name": "tablet", "platform": "android", "version": "1.4.7", "build": "147",
               "previously_incompatible": False}
        status = {"risk": "client_compat_warning", "newly_incompatible_count": 1, "affected_clients": [row]}
        view = {"upgrade": status, "confirm_client_compat": "proof"}
        self.assertEqual(drill.warning(view, ["tablet"]), "proof")
        both = dict(status, newly_incompatible_count=2, affected_clients=[row, dict(row, name="phone", platform="ios")])
        self.assertEqual(drill.warning(dict(view, upgrade=both), ["tablet", "phone"], ("android", "ios")), "proof")
        with self.assertRaises(drill.DrillError):
            drill.warning(dict(view, upgrade=both), ["tablet", "phone"])
        for change in ({"risk": "hard_block"}, {"newly_incompatible_count": 2}, {"affected_clients": [row, row]},
                       {"affected_clients": [dict(row, name="phone")]}, {"affected_clients": [dict(row, build="146")]}):
            with self.subTest(change=change), self.assertRaises(drill.DrillError):
                drill.warning(dict(view, upgrade={**status, **change}), ["tablet"])
        with self.assertRaises(drill.DrillError):
            drill.warning({"upgrade": status}, ["tablet"])

    def test_refused_socket_must_not_receive_business_or_replay_data(self):
        build = {"version": "v0.18.0", "build": 209901010002}
        hello = {"type": "hello", "server_version": build["version"], "build": build["build"],
                 "protocol": 1, "min_client_protocol": 2, "min_app_build": 0}
        refusal, close = {"type": "error", "code": "app_too_old"}, {"close": 1008}
        self.assertTrue(drill.rejection([hello, refusal, close], build))
        self.assertFalse(drill.rejection([hello, refusal, close], build, 3))
        self.assertTrue(drill.rejection([dict(hello, min_client_protocol=3), refusal, close], build, 3))
        for frames in ([dict(hello, event_seq=1), refusal, close], [hello, {"type": "read_settings"}, refusal, close],
                       [hello, dict(refusal, code="unauthorized"), close], [hello, refusal, {"close": 1000}],
                       [hello, close], [refusal, hello, close]):
            with self.subTest(frames=frames):
                self.assertFalse(drill.rejection(frames, build))

    def test_regressions_can_run_individually(self):
        for scenario in ("fresh-install", "legacy-backup", "plain-packages", "release-confirm-restart", "dev-confirm-restart"):
            with self.subTest(scenario=scenario):
                self.assertEqual(drill.parse_args(["--scenario", scenario]).scenario, scenario)

    def test_package_origin_counts_requests_separately_from_the_hub_feed(self):
        with tempfile.TemporaryDirectory() as directory:
            Path(directory, "latest.json").write_text("{}")
            with drill.publish(directory) as (url, server):
                for suffix, count in (("/latest.json", 0), ("/package-origin/latest.json", 0),
                                      ("/standalone-manager-origin/latest.json", 1)):
                    with drill.HTTP.open(url + suffix, timeout=3) as response:
                        self.assertEqual(json.load(response), {})
                    with server.origin_lock:
                        self.assertEqual(server.origin_requests, count)

    def test_confirmation_retry_can_refresh_layers_but_cannot_rewrite_or_duplicate_history(self):
        row = {"to_build": 2, "source": "web-dev", "result": "updated", "ended": "t1",
               "layers": [{"layer": "hub", "state": "confirming"}]}
        retry = dict(row, layers=[{"layer": "hub", "state": "not_needed"}])
        before = drill.confirmation_history([row], 2)
        self.assertEqual(drill.confirmation_history([{"to_build": 1}, retry], 2), before)
        for changed in ([row, retry], [dict(retry, ended="t2")], [dict(retry, result="failed")], []):
            self.assertNotEqual(drill.confirmation_history(changed, 2), before)

    def test_only_a_managers_own_feature_record_may_differ_after_going_back(self):
        before = {"notes": "kept", "unknown": None, "feature_seen_stage": {"a": "beta"}}
        restarted = {"notes": "kept", "unknown": None, "feature_seen_stage": {"b": "dev"}, "feature_kept_previous": ["a"]}
        self.assertEqual(drill.owner_settings(restarted), drill.owner_settings(before))
        for changed in (dict(before, notes="lost"), {"notes": "kept"}, dict(before, added=1)):
            self.assertNotEqual(drill.owner_settings(changed), drill.owner_settings(before))

    def test_web_cleanup_blocker_releases_detached_directory_after_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            web = Path(directory) / "web"
            child = web / "assets"
            child.mkdir(parents=True)
            child.chmod(0o750)
            (child / "index").touch()
            detached = web.with_name("web-previous")
            with self.assertRaises(drill.DrillError), drill.block_web_cleanup(child):
                self.assertEqual(stat.S_IMODE(child.stat().st_mode), 0)
                web.rename(detached)
                raise drill.DrillError("interrupted")
            self.assertEqual(stat.S_IMODE((detached / child.name).stat().st_mode), 0o750)
            self.assertTrue((detached / child.name / "index").is_file())

    def test_report_and_cleanup_on_success_failure_and_interrupt(self):
        for error in (None, drill.DrillError("failed fixture"), TimeoutError(), KeyboardInterrupt()):
            for keep in (False, True):
                with self.subTest(error=error, keep=keep), tempfile.TemporaryDirectory() as parent:
                    root = Path(parent) / "sandbox"
                    root.mkdir()
                    args = drill.parse_args(["--keep-on-fail"] if keep else [])
                    output = io.StringIO()
                    with (patch.object(drill.tempfile, "mkdtemp", return_value=str(root)),
                          patch.object(drill, "execute", side_effect=error) as execute,
                          contextlib.redirect_stdout(output)):
                        code = drill.main(args)
                    execute.assert_called_once()
                    records = output.getvalue().splitlines()
                    self.assertEqual(records[-1], "PASS" if error is None else "FAIL")
                    self.assertEqual(code, 0 if error is None else 1)
                    retained = keep and error is not None
                    self.assertEqual(root.exists(), retained)
                    if retained:
                        self.assertEqual(json.loads(records[-2])["evidence"], str(root))
                        self.assertTrue((root / "driver.log").is_file())

    def test_the_sandbox_hides_an_installed_herdr(self):
        elsewhere = {"/usr/bin/herdr": "/opt/herdr/herdr"}
        for installed, hidden in ((set(), []), ({"/usr/local/bin/herdr"}, ["/usr/local/bin/herdr"]),
                                  ({"/usr/bin/herdr"}, [])):
            with self.subTest(installed=installed), \
                    patch.object(Path, "is_file", lambda path: str(path) in installed), \
                    patch.object(Path, "resolve", lambda path: Path(elsewhere.get(str(path), path))):
                command = [str(part) for part in drill.namespace(Path("/drill-root"), "normal")]
                covered = [command[i + 1] for i, part in enumerate(command) if part == "/dev/null"]
                self.assertEqual(covered, hidden)
                self.assertTrue(all(command.index("/usr") < command.index(path) for path in covered))

    def test_a_long_socket_path_is_reported_before_anything_is_built(self):
        def root(scenario, size):
            case = max((drill.case_directory(Path("/"), scenario, variant)
                        for variant in drill.VARIANTS.get(scenario, ("",))), key=lambda path: len(str(path)))
            return Path("/" + "t" * (size - len(str(case / drill.LONGEST_SOCKET)) - 1))

        for scenario in ("normal", "legacy-backup"):
            drill.check_socket_paths(root(scenario, 107), (scenario,))
            with self.assertRaisesRegex(drill.DrillError, "is 108 bytes and the limit is 107.*TMPDIR: /t+/case-" + scenario):
                drill.check_socket_paths(root(scenario, 108), (scenario,))
        with tempfile.TemporaryDirectory() as directory, patch.object(drill, "prepare") as prepare, \
                patch.object(drill.shutil, "which", return_value="/usr/bin/bwrap"), \
                patch.object(drill.os, "getuid", return_value=1000), patch.object(drill.sys, "platform", "linux"), \
                self.assertRaisesRegex(drill.DrillError, "socket path is"):
            drill.execute(Path(directory, "t" * 100), drill.parse_args(["--scenario", "normal"]))
        prepare.assert_not_called()

    def test_every_default_run_fits_the_socket_limit(self):
        root = Path("/tmp/persona-up-12345678")
        drill.check_socket_paths(root, (*drill.SCENARIOS, "history", *drill.CLIENT_FLOORS))

    def test_the_hub_still_logs_the_line_that_the_drill_waits_for(self):
        source = drill.ROOT / "server/internal/hub/updateprogram/finishing.go"
        self.assertIn(drill.UNFINISHED, source.read_text(encoding="utf-8"))

    def test_timed_out_command_is_reaped(self):
        with tempfile.TemporaryDirectory() as directory:
            with open(Path(directory) / "process.log", "wb") as log:
                process = subprocess.Popen([sys.executable, "-c", "import signal; signal.pause()"],
                                           stdout=log, stderr=log, start_new_session=True)
            with self.assertRaises(subprocess.TimeoutExpired):
                drill.finish_command(process, 0.05)
            self.assertEqual(process.returncode, -signal.SIGTERM)

    def test_public_status_rejects_private_material(self):
        event = {"type": "hub_update", "redacted": True, "update": {"state": "preparing"}}
        self.assertTrue(drill.public_event(event, ["synthetic-secret-marker"]))
        for value in ("synthetic-secret-marker", "check /tmp/another-path now", "postgresql://loopback/db"):
            with self.subTest(value=value):
                event["update"]["detail"] = value
                self.assertFalse(drill.public_event(event, ["synthetic-secret-marker"]))


if __name__ == "__main__":
    unittest.main()
