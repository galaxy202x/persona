"""spec/fixtures/counterexamples: schema, provenance, 1-minimality and consumers.

Run: python3 scripts/test/test_counterexample_fixtures.py -v

Each minimized counterexample must obey the shared JSON schema, cite a real domain and invariant, carry deterministic
provenance (seed, original length greater than the minimized length), actually expose its recorded buggy mutation, and
be 1-minimal (removing any single step makes the buggy mutation pass). The domain README's consumer table must name
existing executable replay suites on both the Web client and the Go server.
"""
import json
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DIR = ROOT / "spec/fixtures/counterexamples"
README = DIR / "README.md"

SCHEMA_VERSION = 1
DOMAINS = {"plan-permissions": {"invariant": "U1", "actions": {"preview", "confirm", "server_refresh", "start"}}}
SOURCE_LAYERS = {"web", "server", "go", "rust", "apple", "android", "harmony"}
MUTATIONS = {"retain_confirmation_across_refresh"}
OUTCOMES = {"refused", "accepted"}
REQUIRED_FIELDS = {
    "schema_version",
    "fixture_id",
    "domain",
    "invariant",
    "source_layer",
    "seed",
    "original_length",
    "minimized_steps",
    "expected",
}
ALLOWED_FIELDS = REQUIRED_FIELDS | {"description"}
EXPECTED_FIELDS = {"outcome", "mutation", "violation"}
ROW_REQUIRED = {
    "requested",
    "effective",
    "source",
    "reason",
    "revision",
    "allowed_modes",
    "machine",
    "workspace",
    "launcher",
    "agent",
}
ROW_OPTIONAL = {"unverified_cause", "unverified_detail", "owner_confirmable", "role_id", "role", "host", "model"}
ROW_FIELDS = ROW_REQUIRED | ROW_OPTIONAL
UNVERIFIED_CAUSES = {"agent_unknown", "computer_offline", "launch_failed", "target_unresolved"}
TOP_DIRS = {
    "android",
    "apple",
    "deploy",
    "docs",
    "integrations",
    "schema",
    "scripts",
    "sdk",
    "server",
    "site",
    "spec",
    "web",
}
QUOTED = re.compile(r"`([^`\s]+)`")
LINK = re.compile(r"\]\(\s*<?([^()\s>]+)>?(?:\s+\"[^\"]*\")?\s*\)")
CONSUMER_ROW = re.compile(r"^\|\s*[^|]+\|\s*`([^`]+)`\s*\|")


def load_fixtures():
    return [(path.name, json.loads(path.read_text(encoding="utf-8"))) for path in sorted(DIR.glob("*.json"))]


# windows_path mirrors server/internal/proto/nodepath.go: a drive path (C:\... or C:/...) needs a letter drive and
# a root separator, and a share path (\\server\share\...) needs non-empty server and share segments, neither "."
# nor "..".
def windows_path(p):
    if len(p) >= 3 and p[1] == ":" and p[2] in ("\\", "/"):
        code = ord(p[0]) | 0x20
        return 0x61 <= code <= 0x7A
    if not p.startswith("\\\\"):
        return False
    tail = p[2:]
    sep = first_path_separator(tail)
    if sep <= 0:
        return False
    server = tail[:sep]
    if server in (".", ".."):
        return False
    after_server = tail[sep + 1 :]
    share_end = first_path_separator(after_server)
    share = after_server if share_end < 0 else after_server[:share_end]
    return share not in ("", ".", "..")


def first_path_separator(p):
    match = re.search(r"[\\/]", p)
    return -1 if match is None else match.start()


def node_abs(p):
    return p.startswith("/") or windows_path(p)


def owner_confirmable(row):
    return (
        row.get("reason") == "unverified"
        and row.get("unverified_cause") == "agent_unknown"
        and bool(row.get("requested"))
        and row.get("requested") != "plan"
        and bool(row.get("machine"))
        and bool(row.get("launcher"))
        and bool(row.get("agent"))
        and bool(row.get("host"))
        and node_abs(row.get("workspace") or "")
    )


def validate_row(row, where):
    if not isinstance(row, dict):
        raise ValueError(f"{where}: row must be an object")
    missing = sorted(ROW_REQUIRED - row.keys())
    if missing:
        raise ValueError(f"{where}: missing row fields {missing}")
    unknown = sorted(row.keys() - ROW_FIELDS)
    if unknown:
        raise ValueError(f"{where}: unknown row fields {unknown}")
    for key in ("requested", "effective", "source", "reason", "revision", "machine", "workspace", "launcher", "agent"):
        if not isinstance(row[key], str):
            raise ValueError(f"{where}: {key} must be a string")
    if not isinstance(row["allowed_modes"], list) or not all(isinstance(mode, str) for mode in row["allowed_modes"]):
        raise ValueError(f"{where}: allowed_modes must be a list of strings")
    for key in ("unverified_cause", "role_id", "role", "host", "model"):
        if key in row and not isinstance(row[key], str):
            raise ValueError(f"{where}: {key} must be a string")
    if "owner_confirmable" in row and not isinstance(row["owner_confirmable"], bool):
        raise ValueError(f"{where}: owner_confirmable must be a boolean")
    if row.get("unverified_cause") is not None and row["unverified_cause"] not in UNVERIFIED_CAUSES:
        raise ValueError(f"{where}: unknown unverified_cause {row['unverified_cause']!r}")
    if row.get("owner_confirmable") is True and not owner_confirmable(row):
        raise ValueError(f"{where}: owner_confirmable row must be unverified/agent_unknown with a resolved target")


def validate_preview(step, where):
    rows = step.get("rows")
    if not isinstance(rows, list) or not rows:
        raise ValueError(f"{where}: rows must be a non-empty list")
    for index, row in enumerate(rows):
        validate_row(row, f"{where}.rows[{index}]")
    ready = sum(1 for row in rows if row["reason"] == "")
    blocked = len(rows) - ready
    if step.get("ready_count") != ready or step.get("blocked_count") != blocked:
        raise ValueError(
            f"{where}: ready_count/blocked_count must be {ready}/{blocked}, got {step.get('ready_count')}/{step.get('blocked_count')}"
        )


# Security fields compared by permconfirm.samePreviewSlice in
# server/internal/assistant/task/permconfirm/policy.go. samePreviewSlice normalizes the server's derived
# owner_confirmable and unverified_cause legacy notes away and treats empty allowed_modes as nil; every other
# TaskPermissionPreview wire field is compared by value. The one conditional exception is source: when ownerConfirms
# holds for the submitted and fresh row, samePreviewSlice copies the fresh source over the submitted one.
COMPARED_ROW_FIELDS = (
    "requested",
    "effective",
    "source",
    "reason",
    "revision",
    "allowed_modes",
    "machine",
    "role_id",
    "role",
    "workspace",
    "launcher",
    "host",
    "agent",
    "model",
)


def canonical_row(row):
    canonical = {}
    for field in COMPARED_ROW_FIELDS:
        value = row.get(field)
        if field == "allowed_modes":
            canonical[field] = list(value or [])
        else:
            canonical[field] = "" if value is None else value
    return canonical


def owner_confirms(submitted, fresh):
    sub = canonical_row(submitted)
    return (
        sub["source"] == "owner_confirmed"
        and owner_confirmable(fresh)
        and sub["revision"] == canonical_row(fresh)["revision"]
    )


def row_changed(before, after):
    left = canonical_row(before)
    right = canonical_row(after)
    if owner_confirms(before, after):
        left["source"] = right["source"]
    return left != right


def rows_equal(left, right):
    if left is None or right is None or len(left) != len(right):
        return False
    return all(not row_changed(a, b) for a, b in zip(left, right))


def replay(steps, where, mutation=None):
    """Replay the minimized steps; return the safe outcome and whether the buggy mutation is triggered.

    With mutation=None this models the fail-closed contract: the client submits the preview it displayed and the
    confirmations it recorded; the server refuses when the submitted preview differs from its fresh preview or when
    blocked rows remain with no ready row. With a mutation name it returns whether a buggy implementation that keeps
    the earlier confirmation across the refresh would accept it.
    """
    displayed = None
    fresh = None
    confirmed = []
    buggy_violation = False
    outcome = None
    for index, step in enumerate(steps):
        if not isinstance(step, dict) or not isinstance(step.get("kind"), str):
            raise ValueError(f"{where}.minimized_steps[{index}]: step must have a string kind")
        kind = step["kind"]
        if kind not in DOMAINS["plan-permissions"]["actions"]:
            raise ValueError(f"{where}.minimized_steps[{index}]: unknown action kind {kind!r}")
        if kind == "preview":
            if set(step.keys()) != {"kind", "rows", "ready_count", "blocked_count"}:
                raise ValueError(f"{where}.minimized_steps[{index}]: unexpected preview fields {sorted(step.keys())}")
            validate_preview(step, f"{where}.minimized_steps[{index}]")
            displayed = step["rows"]
            fresh = step["rows"]
            confirmed = []
        elif kind == "confirm":
            if set(step.keys()) != {"kind", "index"} or not isinstance(step.get("index"), int) or isinstance(step.get("index"), bool):
                raise ValueError(f"{where}.minimized_steps[{index}]: confirm needs an integer index")
            if displayed is None:
                raise ValueError(f"{where}.minimized_steps[{index}]: confirm before preview")
            if not 0 <= step["index"] < len(displayed):
                raise ValueError(f"{where}.minimized_steps[{index}]: confirm index out of range")
            row = displayed[step["index"]]
            if owner_confirmable(row):
                confirmed.append(step["index"])
        elif kind == "server_refresh":
            if set(step.keys()) != {"kind", "rows", "ready_count", "blocked_count"}:
                raise ValueError(f"{where}.minimized_steps[{index}]: unexpected server_refresh fields {sorted(step.keys())}")
            validate_preview(step, f"{where}.minimized_steps[{index}]")
            if displayed is None:
                raise ValueError(f"{where}.minimized_steps[{index}]: server_refresh before preview")
            fresh = step["rows"]
        elif kind == "start":
            if set(step.keys()) != {"kind"}:
                raise ValueError(f"{where}.minimized_steps[{index}]: unexpected start fields {sorted(step.keys())}")
            if displayed is None or fresh is None:
                raise ValueError(f"{where}.minimized_steps[{index}]: start before preview")
            if mutation == "retain_confirmation_across_refresh":
                if any(
                    index < len(fresh)
                    and (
                        row_changed(displayed[index], fresh[index])
                        or not owner_confirmable(fresh[index])
                        or fresh[index]["revision"] == ""
                    )
                    for index in confirmed
                ):
                    buggy_violation = True
            elif mutation is not None:
                raise ValueError(f"{where}: unknown mutation {mutation!r}")
            if not rows_equal(displayed, fresh):
                outcome = "refused"
            else:
                applied = [
                    idx
                    for idx in confirmed
                    if idx < len(fresh)
                    and owner_confirmable(fresh[idx])
                    and fresh[idx]["revision"] != ""
                    and not row_changed(displayed[idx], fresh[idx])
                ]
                ready = sum(1 for row in fresh if row["reason"] == "")
                blocked = len(fresh) - ready
                applied_count = min(len(set(applied)), blocked)
                ready_after = ready + applied_count
                blocked_after = blocked - applied_count
                outcome = "refused" if blocked_after > 0 and ready_after == 0 else "accepted"
    if outcome is None:
        raise ValueError(f"{where}: minimized steps never reach a start action")
    return outcome, buggy_violation


def validate_fixture(file_name, fixture):
    if not isinstance(fixture, dict):
        raise ValueError(f"{file_name}: top-level value must be an object")
    missing = sorted(REQUIRED_FIELDS - fixture.keys())
    if missing:
        raise ValueError(f"{file_name}: missing required fields {missing}")
    unknown = sorted(fixture.keys() - ALLOWED_FIELDS)
    if unknown:
        raise ValueError(f"{file_name}: unknown top-level fields {unknown}")
    if fixture["schema_version"] != SCHEMA_VERSION or isinstance(fixture["schema_version"], bool):
        raise ValueError(f"{file_name}: schema_version must be {SCHEMA_VERSION}")
    for field in ("fixture_id", "domain", "invariant", "source_layer"):
        if not isinstance(fixture[field], str) or not fixture[field].strip():
            raise ValueError(f"{file_name}: {field} must be a non-empty string")
    if fixture["fixture_id"] != Path(file_name).stem:
        raise ValueError(f"{file_name}: fixture_id {fixture['fixture_id']!r} must match the file stem")
    if fixture["domain"] not in DOMAINS:
        raise ValueError(f"{file_name}: unknown domain {fixture['domain']!r}")
    if fixture["invariant"] != DOMAINS[fixture["domain"]]["invariant"]:
        raise ValueError(f"{file_name}: invariant {fixture['invariant']!r} does not match domain {fixture['domain']!r}")
    if fixture["source_layer"] not in SOURCE_LAYERS:
        raise ValueError(f"{file_name}: unknown source_layer {fixture['source_layer']!r}")
    if not isinstance(fixture["seed"], int) or isinstance(fixture["seed"], bool):
        raise ValueError(f"{file_name}: seed must be an integer")
    if not isinstance(fixture["original_length"], int) or isinstance(fixture["original_length"], bool):
        raise ValueError(f"{file_name}: original_length must be an integer")
    steps = fixture["minimized_steps"]
    if not isinstance(steps, list) or not steps:
        raise ValueError(f"{file_name}: minimized_steps must be a non-empty list")
    if fixture["original_length"] <= len(steps):
        raise ValueError(
            f"{file_name}: original_length {fixture['original_length']} must exceed the minimized length {len(steps)}"
        )
    if "description" in fixture and (not isinstance(fixture["description"], str) or not fixture["description"].strip()):
        raise ValueError(f"{file_name}: description must be a non-empty string when present")
    expected = fixture["expected"]
    if not isinstance(expected, dict) or set(expected.keys()) != EXPECTED_FIELDS:
        raise ValueError(f"{file_name}: expected must have fields {sorted(EXPECTED_FIELDS)}")
    if expected["outcome"] not in OUTCOMES:
        raise ValueError(f"{file_name}: unknown expected outcome {expected['outcome']!r}")
    if expected["mutation"] not in MUTATIONS:
        raise ValueError(f"{file_name}: unknown expected mutation {expected['mutation']!r}")
    if not isinstance(expected["violation"], str) or not expected["violation"].strip():
        raise ValueError(f"{file_name}: expected violation must be a non-empty string")
    return fixture


class PreviewDriftComparisonTest(unittest.TestCase):
    BASE_ROW = {
        "requested": "bypassPermissions",
        "effective": "",
        "source": "launcher",
        "reason": "unverified",
        "unverified_cause": "agent_unknown",
        "owner_confirmable": True,
        "revision": "rev-1",
        "allowed_modes": [],
        "machine": "mac",
        "workspace": "/project/a",
        "launcher": "cc-wrap",
        "host": "herdr",
        "agent": "claude",
    }

    def row(self, **overrides):
        row = dict(self.BASE_ROW)
        row.update(overrides)
        return row

    def test_row_changed_compares_every_security_wire_field(self):
        changes = {
            "requested": "default",
            "effective": "default",
            "source": "default",
            "reason": "blocked_dependency",
            "revision": "rev-2",
            "allowed_modes": ["default"],
            "machine": "linux",
            "role_id": "role-1",
            "role": "Role One",
            "workspace": "/project/b",
            "launcher": "claude",
            "host": "other-host",
            "agent": "codex",
            "model": "model-x",
        }
        self.assertEqual(set(changes), set(COMPARED_ROW_FIELDS))
        for field, value in changes.items():
            with self.subTest(field=field):
                changed = self.row(**{field: value})
                self.assertTrue(row_changed(self.BASE_ROW, changed))
                self.assertFalse(rows_equal([self.BASE_ROW], [changed]))

    def test_same_revision_permission_drift_fails_closed(self):
        for field, value in (("allowed_modes", ["default"]), ("effective", "default")):
            with self.subTest(field=field):
                changed = self.row(**{field: value})
                self.assertEqual(changed["revision"], self.BASE_ROW["revision"])
                self.assertTrue(row_changed(self.BASE_ROW, changed))
                self.assertFalse(rows_equal([self.BASE_ROW], [changed]))
                steps = [
                    {"kind": "preview", "rows": [self.BASE_ROW], "ready_count": 0, "blocked_count": 1},
                    {"kind": "confirm", "index": 0},
                    {"kind": "server_refresh", "rows": [changed], "ready_count": 0, "blocked_count": 1},
                    {"kind": "start"},
                ]
                outcome, violated = replay(
                    steps, f"same-revision-{field}", mutation="retain_confirmation_across_refresh"
                )
                self.assertTrue(violated)
                self.assertEqual(outcome, "refused")

    def test_canonical_row_normalizes_omitted_optional_fields_and_empty_modes(self):
        omitted = {
            key: value
            for key, value in self.BASE_ROW.items()
            if key not in ("role_id", "role", "model", "host", "allowed_modes")
        }
        expanded = self.row(role_id="", role="", model="", host="", allowed_modes=[])
        self.assertFalse(row_changed(omitted, expanded))

    def test_row_changed_normalizes_derived_legacy_notes(self):
        unconfirmable = self.row(unverified_cause="computer_offline", owner_confirmable=False)
        self.assertFalse(row_changed(self.BASE_ROW, unconfirmable))
        self.assertTrue(owner_confirmable(self.BASE_ROW))
        self.assertFalse(owner_confirmable(unconfirmable))

    def test_owner_confirms_normalizes_source_only_for_owner_confirmed_fresh_rows(self):
        submitted = self.row(source="owner_confirmed")
        fresh = self.row(source="launcher")
        self.assertEqual(submitted["revision"], fresh["revision"])
        self.assertTrue(owner_confirms(submitted, fresh))
        self.assertFalse(row_changed(submitted, fresh))
        self.assertTrue(rows_equal([submitted], [fresh]))

        negative_cases = {
            "reverse direction": (self.row(source="launcher"), self.row(source="owner_confirmed")),
            "unrelated source change": (self.row(source="launcher"), self.row(source="default")),
            "reason is not unverified": (
                self.row(source="owner_confirmed", reason="blocked_dependency"),
                self.row(source="launcher", reason="blocked_dependency"),
            ),
            "requested is plan": (
                self.row(source="owner_confirmed", requested="plan"),
                self.row(source="launcher", requested="plan"),
            ),
            "relative workspace": (
                self.row(source="owner_confirmed", workspace="project/a"),
                self.row(source="launcher", workspace="project/a"),
            ),
            "mismatched revision": (
                self.row(source="owner_confirmed", revision="rev-1"),
                self.row(source="launcher", revision="rev-2"),
            ),
        }
        for label, (submitted, fresh) in negative_cases.items():
            with self.subTest(case=label):
                self.assertFalse(owner_confirms(submitted, fresh))
                self.assertTrue(row_changed(submitted, fresh))
                self.assertFalse(rows_equal([submitted], [fresh]))

    def test_owner_confirmable_workspace_matches_node_abs(self):
        for label, workspace in (
            ("POSIX absolute", "/project/a"),
            ("Windows drive with backslash", "C:\\project\\a"),
            ("Windows drive with slash", "C:/project/a"),
            ("UNC share", "\\\\server\\share"),
            ("UNC share with trailing separator", "\\\\server\\share\\"),
            ("UNC share directory", "\\\\server\\share\\dir"),
            ("UNC share with repeated separator below root", "\\\\server\\share\\\\me"),
            ("UNC share with forward slash", "\\\\server/share"),
            ("UNC share directory with forward slash", "\\\\server/share/dir"),
        ):
            with self.subTest(case=label):
                row = self.row(workspace=workspace)
                self.assertTrue(node_abs(workspace))
                self.assertTrue(owner_confirmable(row))
                self.assertTrue(owner_confirms(self.row(source="owner_confirmed", workspace=workspace), row))
        for label, workspace in (
            ("relative workspace", "project/a"),
            ("empty workspace", ""),
            ("bare drive", "C:"),
            ("drive-relative path", "C:project"),
            ("non-letter drive", "1:\\project"),
            ("UNC prefix only", "\\\\"),
            ("UNC prefix with third separator", "\\\\\\"),
            ("UNC leading extra separator", "\\\\\\share\\x"),
            ("incomplete UNC server", "\\\\server"),
            ("incomplete UNC share", "\\\\server\\"),
            ("UNC share empty after repeated separator", "\\\\server\\\\"),
            ("UNC repeated separator before share", "\\\\server\\\\share"),
            ("UNC repeated forward separators before share", "\\\\server//share"),
            ("UNC mixed separators before share", "\\\\server\\/share"),
            ("UNC repeated separator before share directory", "\\\\server\\\\sub\\dir"),
            ("UNC dot server", "\\\\.\\share"),
            ("UNC dotdot server", "\\\\..\\share"),
            ("UNC dot share", "\\\\server\\."),
            ("UNC dotdot share", "\\\\server\\.."),
            ("UNC dot share with rest", "\\\\server\\.\\x"),
            ("UNC dotdot share with rest", "\\\\server\\..\\other"),
        ):
            with self.subTest(case=label):
                row = self.row(workspace=workspace)
                self.assertFalse(node_abs(workspace))
                self.assertFalse(owner_confirmable(row))
                self.assertFalse(owner_confirms(self.row(source="owner_confirmed", workspace=workspace), row))

    def test_buggy_mutation_flags_empty_revision_without_other_drift(self):
        empty = self.row(revision="")
        steps = [
            {"kind": "preview", "rows": [empty], "ready_count": 0, "blocked_count": 1},
            {"kind": "confirm", "index": 0},
            {"kind": "server_refresh", "rows": [dict(empty)], "ready_count": 0, "blocked_count": 1},
            {"kind": "start"},
        ]
        outcome, violated = replay(steps, "empty-revision-no-drift", mutation="retain_confirmation_across_refresh")
        self.assertTrue(violated)
        self.assertEqual(outcome, "refused")

        kept = self.row(revision="rev-1")
        kept_steps = [
            {"kind": "preview", "rows": [kept], "ready_count": 0, "blocked_count": 1},
            {"kind": "confirm", "index": 0},
            {"kind": "server_refresh", "rows": [dict(kept)], "ready_count": 0, "blocked_count": 1},
            {"kind": "start"},
        ]
        _, kept_violated = replay(kept_steps, "kept-revision-no-drift", mutation="retain_confirmation_across_refresh")
        self.assertFalse(kept_violated)


class CounterexampleFixturesTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.fixtures = load_fixtures()
        cls.readme = README.read_text(encoding="utf-8")

    def test_directory_and_readme_exist(self):
        self.assertTrue(DIR.is_dir(), f"{DIR} must exist")
        self.assertTrue(README.is_file(), f"{README} must exist")
        self.assertIn("## Consumers", self.readme)
        self.assertGreaterEqual(len(self.fixtures), 2, "expected at least two minimized counterexamples")

    def test_every_fixture_obeys_the_schema(self):
        for file_name, fixture in self.fixtures:
            with self.subTest(fixture=file_name):
                validate_fixture(file_name, fixture)

    def test_fixture_ids_are_unique(self):
        ids = [fixture["fixture_id"] for _, fixture in self.fixtures]
        self.assertEqual(len(ids), len(set(ids)), f"duplicate fixture ids: {ids}")

    def test_minimized_steps_expose_the_mutation_and_are_one_minimal(self):
        for file_name, fixture in self.fixtures:
            with self.subTest(fixture=file_name):
                steps = fixture["minimized_steps"]
                mutation = fixture["expected"]["mutation"]
                _, violated = replay(steps, file_name, mutation=mutation)
                self.assertTrue(violated, f"{file_name}: minimized steps do not trigger mutation {mutation!r}")
                for index in range(len(steps)):
                    reduced = steps[:index] + steps[index + 1 :]
                    try:
                        _, still_violated = replay(reduced, file_name, mutation=mutation)
                    except ValueError:
                        still_violated = False
                    self.assertFalse(
                        still_violated,
                        f"{file_name}: removing step {index} ({steps[index].get('kind')}) still triggers the mutation; not 1-minimal",
                    )

    def test_safe_replay_matches_the_expected_outcome(self):
        for file_name, fixture in self.fixtures:
            with self.subTest(fixture=file_name):
                outcome, _ = replay(fixture["minimized_steps"], file_name)
                self.assertEqual(outcome, fixture["expected"]["outcome"], f"{file_name}: safe replay outcome mismatch")

    def test_readme_consumers_exist_on_disk_and_cover_web_and_server(self):
        section = self.readme.split("## Consumers", 1)[1].split("\n## ", 1)[0]
        consumers = [match.group(1) for line in section.splitlines() if (match := CONSUMER_ROW.match(line))]
        self.assertGreaterEqual(len(consumers), 2, f"expected at least two consumer rows, got {consumers}")
        for path in consumers:
            self.assertTrue((ROOT / path).is_file(), f"README consumer path does not exist: {path}")
        self.assertTrue(any(path.startswith("web/") and path.endswith(".test.tsx") for path in consumers),
                        f"expected a Web test consumer, got {consumers}")
        self.assertTrue(any(path.startswith("server/") and path.endswith("_test.go") for path in consumers),
                        f"expected a Go test consumer, got {consumers}")

    def test_readme_paths_and_links_exist(self):
        for token in QUOTED.findall(self.readme):
            path = re.split("[:\uff1a]", token.split("#", 1)[0], maxsplit=1)[0].rstrip(".,;/")
            if "/" not in path or path.split("/", 1)[0] not in TOP_DIRS:
                continue
            if any(mark in path for mark in ("<", ">", "*", "{", "$", "...")) or path.endswith(("-", "_")):
                continue
            self.assertTrue((ROOT / path).exists(), f"README names a path that does not exist: {path}")
        for target in LINK.findall(self.readme):
            if target.startswith(("http://", "https://", "#", "mailto:")):
                continue
            resolved = (README.parent / target.split("#", 1)[0]).resolve()
            self.assertTrue(resolved.exists(), f"README link target does not exist: {target}")


if __name__ == "__main__":
    unittest.main()
