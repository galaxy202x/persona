"""spec/fixtures/needs-you/u8: U8 needs-you / owner-attention cross-surface conservation fixtures.

Run: python3 -B scripts/test/test_needs_you_u8_fixtures.py -v

Validates cases.json against schema.json with the repository's standard-library schema validator, then replays every
event sequence through a small reference model of the cross-client contract documented in
spec/fixtures/needs-you/u8/README.md: conservation (>= 1 at convergence), single-ownership exclusivity (<= 1 per
scope), suppressed-zero, single semantic source, parent-child once, pipeline dock once, scope disjoint, generation
fenced stale-snapshot rejection, visibility policy (listed vs counted, listed_not_counted across
muted, quiet_task, can_wait and briefing_held) and unknown-not-zero. Every one of the 24 required scenarios
must be present.

All 24 scenarios are deterministic and every source reference is a repository file:line verified to exist.
"""
import copy
import importlib.util
import json
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
DIR = ROOT / "spec" / "fixtures" / "needs-you" / "u8"
SCHEMA_PATH = DIR / "schema.json"
CASES_PATH = DIR / "cases.json"
BASELINE_PATH = DIR / "known_differences_baseline.json"
BASELINE_REL = "spec/fixtures/needs-you/u8/known_differences_baseline.json"
README_PATH = DIR / "README.md"

REQUIRED_CASES = (
    "supervised_failed_start_suppressed",
    "supervised_interruption_handoff_suppressed",
    "unsupervised_failed_start_counted",
    "superseded_replacement_suppressed",
    "cardless_pipeline_owner_action_dock_view",
    "cardless_pipeline_owns_dock_slot",
    "parent_waiting_child_action_once",
    "parent_parked_child_action_visible",
    "briefing_held_suppressed",
    "can_wait_suppressed",
    "dismissed_decision_suppressed",
    "later_deferred_suppressed",
    "stale_snapshot_generation_fenced",
    "push_snapshot_converges",
    "stale_push_generation_fenced",
    "overflow_visibility_header_not_counted",
    "muted_listed_not_counted",
    "archived_suppressed_not_listed",
    "bot_home_listed_and_counted",
    "main_tray_and_badge_scope_partition",
    "main_and_direction_scope_disjoint",
    "quiet_task_supervisor_routing",
    "unknown_count_remains_unknown",
    "optional_field_absent_counts_stay_available",
)

PHASES = (
    "active",
    "deferred",
    "dismissed",
    "briefing_held",
    "can_wait",
    "parked",
    "superseded",
    "supervisor_held",
    "resolved",
)
SUPPRESSED_PHASES = frozenset(phase for phase in PHASES if phase != "active")
# Listing is decoupled from the active phase. Documented listed phases are active rows, Can wait
# decisions folded at the foot of Needs you (docs/design/DESIGN_SYSTEM.md:1314,
# docs/assistant/todo-status-sop.md:424-425) and briefing-held decisions or held questions
# (docs/design/DESIGN_SYSTEM.md:1226, spec/fixtures/needs-you/README.md:23,
# docs/protocol/counts.md:152). The other phases have no Needs you row.
LISTED_PHASES = ("active", "can_wait", "briefing_held")
LISTED_NOT_COUNTED_PHASES = ("can_wait", "briefing_held")
HIDDEN_PHASES = tuple(phase for phase in PHASES if phase not in LISTED_PHASES)
# Archived and overflow-hidden rows are not listed; muted rows stay listed and uncounted.
LISTED_VISIBILITIES = ("visible", "folded", "muted")
HIDDEN_VISIBILITIES = ("overflow", "archived")
VISIBILITIES = ("visible", "folded", "overflow", "archived", "muted")
OWNERS = ("main", "d1")
SLOTS = ("main_tray", "main_badge", "d1_tree", "dock")
ROLLUPS = ("none", "parent_waiting", "parent_parked")
SURFACES = ("main_tray", "main_badge", "d1_tree", "dock")
SURFACE_SCOPE = {"main_tray": "main", "main_badge": "main", "d1_tree": "d1"}
OWNER_SURFACES = {"main": ("main_tray", "main_badge"), "d1": ("d1_tree",)}
SOURCE_RE = re.compile(r"^([A-Za-z0-9_./-]+):([0-9]+)$")

ACTION_TARGETS = {
    "answer": "resolved",
    "dismiss": "dismissed",
    "later": "deferred",
    "supervisor_handoff": "supervisor_held",
    "supersede": "superseded",
    "escalate": "active",
    "release_briefing": "active",
}

CLIENTS = ("server", "web", "apple", "android", "harmony")


def load_module(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / "test" / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


ext = load_module("test_extension_schema")


class ReplayError(ValueError):
    pass


def _phases(state):
    return {rid: req["phase"] for rid, req in state.requests.items()}


def _client_view_phases(state):
    return {rid: state.client_view[rid] for rid in sorted(state.requests)}


def check_source_ref(ref, root=ROOT):
    """Verify one file:line reference exists in the repository."""
    match = SOURCE_RE.match(ref)
    if not match:
        return f"source reference {ref!r} is not path:line"
    path_text, line_text = match.group(1), match.group(2)
    path = root / path_text
    if not path.is_file():
        return f"source reference {ref!r} names a missing file"
    lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    line = int(line_text)
    if line < 1 or line > len(lines):
        return f"source reference {ref!r} line {line} is outside 1..{len(lines)}"
    return None


class State:
    def __init__(self, case):
        initial = case["initial"]
        self.requests = {}
        for req in initial["requests"]:
            if req["id"] in self.requests:
                raise ReplayError(f"duplicate request id {req['id']}")
            self.requests[req["id"]] = {
                key: req[key]
                for key in (
                    "owner",
                    "phase",
                    "visibility",
                    "slot",
                    "cardless",
                    "bot_home",
                    "quiet_task",
                    "server_known",
                )
            }
        self.rollup = initial["rollup"]
        self.generation = initial["generation"]
        self.applied_generation = initial["applied_generation"]
        self.client_view = {rid: initial["client_view"][rid] for rid in self.requests}
        fenced = initial.get("fenced", {})
        self.fenced = {rid: bool(fenced.get(rid, False)) for rid in self.requests}
        payload = _phases(self)
        self.pending_reads = [
            {"generation": gen, "payload": dict(payload)} for gen in initial.get("pending_reads", [])
        ]
        self.snapshots = {self.generation: dict(payload)}
        self.counts_view = copy.deepcopy(initial.get("counts_view"))
        self.check_domains()

    def check_domains(self):
        errors = []
        if not set(self.client_view) == set(self.requests):
            errors.append("client_view ids must equal request ids")
        if not set(self.fenced) == set(self.requests):
            errors.append("fenced ids must equal request ids")
        if self.applied_generation > self.generation:
            errors.append("applied_generation must not exceed generation")
        if self.rollup not in ROLLUPS:
            errors.append(f"rollup {self.rollup!r} is not a domain value")
        if self.rollup != "none":
            if "r1" not in self.requests or "r2" not in self.requests:
                errors.append("rollup requires requests r1 and r2")
            else:
                if self.requests["r1"]["cardless"] or self.requests["r2"]["cardless"]:
                    errors.append("rollup cannot be combined with a cardless pipeline")
                if self.rollup == "parent_waiting" and self.requests["r1"]["phase"] != "active":
                    errors.append("parent_waiting requires the parent r1 to be active")
                if self.rollup == "parent_parked" and self.requests["r1"]["phase"] != "parked":
                    errors.append("parent_parked requires the parent r1 to be parked")
        for rid, req in self.requests.items():
            if req["owner"] not in OWNERS:
                errors.append(f"{rid}: unknown owner {req['owner']!r}")
            if req["phase"] not in PHASES:
                errors.append(f"{rid}: unknown phase {req['phase']!r}")
            if req["visibility"] not in VISIBILITIES:
                errors.append(f"{rid}: unknown visibility {req['visibility']!r}")
            if req["slot"] not in SLOTS:
                errors.append(f"{rid}: unknown slot {req['slot']!r}")
            if not isinstance(req["cardless"], bool) or not isinstance(req["bot_home"], bool):
                errors.append(f"{rid}: cardless and bot_home must be booleans")
            if not isinstance(req["quiet_task"], bool) or not isinstance(req["server_known"], bool):
                errors.append(f"{rid}: quiet_task and server_known must be booleans")
            allowed = {"main": ("main_tray", "main_badge", "dock"), "d1": ("d1_tree", "dock")}[req["owner"]]
            if req["slot"] not in allowed:
                errors.append(f"{rid}: slot {req['slot']!r} is outside owner {req['owner']} scope")
            if req["slot"] == "dock" and not req["cardless"]:
                errors.append(f"{rid}: slot dock requires a cardless role_pipeline request")
            if req["bot_home"] and req["visibility"] not in ("visible", "folded"):
                errors.append(f"{rid}: bot_home requires visible or folded visibility")
            if self.client_view.get(rid) not in PHASES:
                errors.append(f"{rid}: client_view {self.client_view.get(rid)!r} is not a phase")
            if not isinstance(self.fenced.get(rid), bool):
                errors.append(f"{rid}: fenced must be a boolean")
        if errors:
            raise ReplayError("; ".join(errors))

    def bump_generation(self):
        self.generation += 1
        self.snapshots[self.generation] = _phases(self)

    def carried_child(self, rid):
        return rid == "r2" and self.rollup == "parent_waiting"

    def listed(self, rid):
        req = self.requests[rid]
        return (
            req["phase"] in LISTED_PHASES
            and req["visibility"] in LISTED_VISIBILITIES
            and not self.carried_child(rid)
        )

    def listed_not_counted_reasons(self, rid):
        """Documented reasons a listed row counts nowhere (empty when counted or hidden)."""
        if not self.listed(rid):
            return ()
        req = self.requests[rid]
        reasons = []
        if req["visibility"] == "muted":
            reasons.append("muted")
        if req["quiet_task"]:
            reasons.append("quiet_task")
        if req["phase"] in LISTED_NOT_COUNTED_PHASES:
            reasons.append(req["phase"])
        return tuple(reasons)

    def listed_not_counted(self, rid):
        return bool(self.listed_not_counted_reasons(rid))

    def suppressed(self, rid):
        return self.requests[rid]["phase"] in SUPPRESSED_PHASES

    def countable_active(self, rid):
        req = self.requests[rid]
        return (
            req["phase"] == "active"
            and req["visibility"] in ("visible", "folded", "overflow")
            and not self.carried_child(rid)
            and req["server_known"]
            and not req["quiet_task"]
        )

    def count(self, rid, surface):
        req = self.requests[rid]
        if (
            not req["server_known"]
            or req["visibility"] not in ("visible", "folded", "overflow")
            or req["phase"] in SUPPRESSED_PHASES
            or req["quiet_task"]
            or self.carried_child(rid)
        ):
            return 0
        if surface == "dock":
            return 1 if req["cardless"] and req["slot"] == "dock" else 0
        if surface == "d1_tree":
            return 1 if req["owner"] == "d1" and req["slot"] == "d1_tree" else 0
        if surface == "main_tray":
            return 1 if req["owner"] == "main" and req["slot"] == "main_tray" else 0
        if surface == "main_badge":
            return 1 if req["owner"] == "main" and req["slot"] == "main_badge" else 0
        raise ReplayError(f"unknown surface {surface!r}")

    def total_count(self, rid):
        return sum(self.count(rid, surface) for surface in SURFACES)

    def header_count(self, rid):
        if self.requests[rid]["visibility"] == "overflow":
            return 0
        return self.total_count(rid)

    def reported(self, rid):
        if not self.requests[rid]["server_known"]:
            return "unknown"
        return self.total_count(rid)

    def converged(self):
        return (
            self.applied_generation == self.generation
            and not self.pending_reads
            and all(self.client_view[rid] == self.requests[rid]["phase"] for rid in self.requests)
        )

    def summary(self):
        requests = {}
        for rid in sorted(self.requests):
            req = self.requests[rid]
            counts = {surface: self.count(rid, surface) for surface in SURFACES}
            total = sum(counts.values())
            requests[rid] = {
                "phase": req["phase"],
                "client_view": self.client_view[rid],
                "listed": self.listed(rid),
                "listed_not_counted": self.listed_not_counted(rid),
                "counts": counts,
                "total_count": total,
                "header_count": self.header_count(rid),
                "reported": self.reported(rid),
                "suppressed": self.suppressed(rid),
                "bot_home": req["bot_home"],
            }
        surface_totals = {
            surface: sum(requests[rid]["counts"][surface] for rid in requests) for surface in SURFACES
        }
        surface_totals["section_header"] = sum(requests[rid]["header_count"] for rid in requests)
        totals = {
            "counted": sum(requests[rid]["total_count"] for rid in requests),
            "listed": sum(1 for rid in requests if requests[rid]["listed"]),
            "listed_not_counted": sum(1 for rid in requests if requests[rid]["listed_not_counted"]),
            "bot_homes": sum(
                1
                for rid in requests
                if self.requests[rid]["bot_home"]
                and self.requests[rid]["phase"] == "active"
                and self.requests[rid]["visibility"] in ("visible", "folded")
                and requests[rid]["total_count"] == 1
            ),
        }
        summary = {
            "converged": self.converged(),
            "requests": requests,
            "surface_totals": surface_totals,
            "totals": totals,
        }
        if self.counts_view is not None:
            present = self.counts_view["present"]
            ids = list(self.counts_view["required"]) + list(self.counts_view["optional"])
            summary["counts_view"] = {
                "available": {key: present[key] for key in ids if key in present},
                "unavailable": [key for key in ids if key not in present],
            }
        return summary

    def _set_field(self, rid, field, value):
        req = self.requests[rid]
        if field == "phase":
            if value not in PHASES:
                raise ReplayError(f"server_update phase {value!r} is not a phase")
            req["phase"] = value
        elif field == "visibility":
            if value not in VISIBILITIES:
                raise ReplayError(f"server_update visibility {value!r} is not a visibility")
            req["visibility"] = value
        elif field == "slot":
            if value not in SLOTS:
                raise ReplayError(f"server_update slot {value!r} is not a slot")
            req["slot"] = value
        elif field in ("cardless", "bot_home", "quiet_task", "server_known"):
            if not isinstance(value, bool):
                raise ReplayError(f"server_update {field} expects a boolean")
            req[field] = value
        else:
            raise ReplayError(f"unknown server_update field {field!r}")

    def apply(self, event):
        kind = event["type"]
        if kind == "server_update":
            rid = event["request"]
            if rid not in self.requests:
                raise ReplayError(f"server_update names unknown request {rid!r}")
            self._set_field(rid, event["field"], event["value"])
            self.bump_generation()
        elif kind == "local_action":
            rid = event["request"]
            if rid not in self.requests:
                raise ReplayError(f"local_action names unknown request {rid!r}")
            req = self.requests[rid]
            action = event["action"]
            if action not in ACTION_TARGETS:
                raise ReplayError(f"unknown local action {action!r}")
            if rid == "r1" and self.rollup != "none":
                raise ReplayError(f"local action {action!r} is disabled for the parent while rolled up")
            if action in ("answer", "dismiss", "later", "supervisor_handoff") and req["phase"] != "active":
                raise ReplayError(f"local action {action!r} requires an active request")
            if action == "supersede" and req["phase"] not in ("active", "parked"):
                raise ReplayError("supersede requires an active or parked request")
            if action == "escalate":
                if req["phase"] not in ("parked", "supervisor_held"):
                    raise ReplayError("escalate requires a parked or supervisor_held request")
                if rid == "r1" and self.rollup == "parent_parked":
                    raise ReplayError("escalate the parent with rollup_action escalate_parent")
            if action == "release_briefing" and req["phase"] != "briefing_held":
                raise ReplayError("release_briefing requires a briefing_held request")
            target = ACTION_TARGETS[action]
            req["phase"] = target
            self.client_view[rid] = target
            self.fenced[rid] = target != "active"
            self.bump_generation()
            self.applied_generation = self.generation
        elif kind == "rollup_action":
            action = event["action"]
            if action == "attach":
                if self.rollup != "none":
                    raise ReplayError("attach requires rollup none")
                if "r1" not in self.requests or "r2" not in self.requests:
                    raise ReplayError("attach requires requests r1 and r2")
                if self.requests["r1"]["phase"] != "active" or self.requests["r2"]["phase"] != "active":
                    raise ReplayError("attach requires both parent and child active")
                if self.requests["r1"]["cardless"] or self.requests["r2"]["cardless"]:
                    raise ReplayError("attach cannot combine with a cardless pipeline")
                self.rollup = "parent_waiting"
                self.bump_generation()
            elif action == "park_parent":
                if self.rollup != "parent_waiting":
                    raise ReplayError("park_parent requires rollup parent_waiting")
                self.rollup = "parent_parked"
                self.requests["r1"]["phase"] = "parked"
                self.client_view["r1"] = "parked"
                self.bump_generation()
                self.applied_generation = self.generation
            elif action == "escalate_parent":
                if self.rollup != "parent_parked":
                    raise ReplayError("escalate_parent requires rollup parent_parked")
                self.rollup = "parent_waiting"
                self.requests["r1"]["phase"] = "active"
                self.client_view["r1"] = "active"
                self.fenced["r1"] = False
                self.bump_generation()
                self.applied_generation = self.generation
            elif action == "detach":
                if self.rollup == "none":
                    raise ReplayError("detach requires an active rollup")
                self.rollup = "none"
                self.bump_generation()
            else:
                raise ReplayError(f"unknown rollup action {action!r}")
        elif kind == "start_read":
            self.pending_reads.append({"generation": self.generation, "payload": _phases(self)})
        elif kind == "deliver_snapshot":
            generation = event["generation"]
            matches = [item for item in self.pending_reads if item["generation"] == generation]
            if not matches:
                raise ReplayError(f"deliver_snapshot generation {generation} is not in flight")
            self.pending_reads.remove(matches[0])
            if generation >= self.applied_generation:
                self.client_view.update(matches[0]["payload"])
                self.applied_generation = generation
        elif kind == "push_snapshot":
            generation = event["generation"]
            if generation not in self.snapshots:
                raise ReplayError(f"push_snapshot generation {generation} was never produced")
            if generation >= self.applied_generation:
                self.client_view.update(self.snapshots[generation])
                self.applied_generation = generation
        else:
            raise ReplayError(f"unknown event type {kind!r}")
        self.check_domains()


def check_invariants(state, summary, where):
    """Check the U8 safety invariants over one summary."""
    errors = []
    requests = summary["requests"]
    if set(requests) != set(state.requests):
        errors.append(f"{where}: summary requests {sorted(requests)} != state requests {sorted(state.requests)}")
        return errors
    # NoDoubleCount: partitioned count surfaces per count scope never double count a request.
    for rid in sorted(requests):
        counts = requests[rid]["counts"]
        if counts["main_tray"] + counts["main_badge"] > 1:
            errors.append(f"{where}: NoDoubleCount {rid} main scope = {counts['main_tray'] + counts['main_badge']}")
        if counts["d1_tree"] > 1:
            errors.append(f"{where}: NoDoubleCount {rid} d1 scope = {counts['d1_tree']}")
    # ConservationAtConvergence: every countable active request is counted on at least one surface.
    if summary["converged"]:
        for rid in sorted(state.requests):
            if state.countable_active(rid) and requests[rid]["total_count"] < 1:
                errors.append(f"{where}: ConservationAtConvergence {rid} is uncounted at convergence")
    # SuppressedZero: suppressed phases count nowhere.
    for rid in sorted(state.requests):
        if state.requests[rid]["phase"] in SUPPRESSED_PHASES and requests[rid]["total_count"] != 0:
            errors.append(
                f"{where}: SuppressedZero {rid} phase {state.requests[rid]['phase']} counts "
                f"{requests[rid]['total_count']}"
            )
    # ParentChildOnce: a carried child counts nowhere; a parked parent counts nowhere; the pair counts once.
    def scope_total(rid):
        owner = state.requests[rid]["owner"]
        return sum(requests[rid]["counts"][surface] for surface in OWNER_SURFACES[owner])

    if state.rollup == "parent_waiting":
        if requests["r2"]["total_count"] != 0:
            errors.append(f"{where}: ParentChildOnce carried child r2 counts {requests['r2']['total_count']}")
        if scope_total("r1") > 1:
            errors.append(f"{where}: ParentChildOnce parent r1 scope total {scope_total('r1')}")
    if state.rollup == "parent_parked":
        if state.requests["r1"]["phase"] != "parked":
            errors.append(f"{where}: ParentChildOnce parent_parked requires r1 parked")
        if requests["r1"]["total_count"] != 0:
            errors.append(f"{where}: ParentChildOnce parked parent r1 counts {requests['r1']['total_count']}")
        if requests["r2"]["total_count"] > 1:
            errors.append(f"{where}: ParentChildOnce child r2 counts {requests['r2']['total_count']}")
    if state.rollup != "none" and scope_total("r1") + scope_total("r2") > 1:
        errors.append(
            f"{where}: ParentChildOnce pair scope total {scope_total('r1') + scope_total('r2')}"
        )
    # PipelineOnce: the dock is the owning surface or a view of the same slot, never additive.
    for rid in sorted(state.requests):
        counts = requests[rid]["counts"]
        if counts["dock"] == 1:
            others = sum(counts[surface] for surface in SURFACES if surface != "dock")
            if others != 0:
                errors.append(f"{where}: PipelineOnce {rid} dock is additive (other surfaces {others})")
        if (
            state.requests[rid]["cardless"]
            and state.countable_active(rid)
            and state.requests[rid]["visibility"] in ("visible", "folded")
            and summary["converged"]
        ):
            slot = state.requests[rid]["slot"]
            if slot == "dock":
                if counts["dock"] != 1:
                    errors.append(f"{where}: PipelineOnce {rid} owning dock count is {counts['dock']}")
            elif counts["dock"] != 0 or counts[slot] != 1:
                errors.append(
                    f"{where}: PipelineOnce {rid} dock view has dock={counts['dock']} slot={counts[slot]}"
                )
    # ScopeDisjoint: main and direction scopes are disjoint; only the pipeline dock is outside them.
    for rid in sorted(state.requests):
        owner = state.requests[rid]["owner"]
        for surface in SURFACES:
            if surface == "dock":
                continue
            if SURFACE_SCOPE[surface] != owner and requests[rid]["counts"][surface] != 0:
                errors.append(f"{where}: ScopeDisjoint {rid} owner {owner} counts on {surface}")
    # NoStaleResurrection: a fenced client view never returns to active.
    for rid in sorted(state.requests):
        if state.fenced[rid] and state.client_view[rid] == "active":
            errors.append(f"{where}: NoStaleResurrection {rid} fenced view is active")
        if requests[rid]["client_view"] != state.client_view[rid]:
            errors.append(f"{where}: NoStaleResurrection {rid} client_view mismatch")
    # VisibilityPolicy: listing is decoupled from the active phase and represents every
    # documented listed-but-uncounted reason (muted, quiet_task, can_wait, briefing_held);
    # archived and overflow visibility suppress listing, and hidden phases have no row.
    for rid in sorted(state.requests):
        req = state.requests[rid]
        visibility = req["visibility"]
        phase = req["phase"]
        listed = requests[rid]["listed"]
        listed_not_counted = requests[rid]["listed_not_counted"]
        total = requests[rid]["total_count"]
        header = requests[rid]["header_count"]
        carried = state.carried_child(rid)
        must_list = (
            phase in LISTED_PHASES
            and visibility in LISTED_VISIBILITIES
            and not carried
        )
        reasons = state.listed_not_counted_reasons(rid)
        expected_not_counted = bool(reasons)
        if listed != must_list:
            errors.append(
                f"{where}: VisibilityPolicy {rid} listed={listed} but phase {phase} "
                f"visibility {visibility} carried={carried} requires listed={must_list}"
            )
        if listed_not_counted != expected_not_counted:
            errors.append(
                f"{where}: VisibilityPolicy {rid} listed_not_counted={listed_not_counted} "
                f"but documented listed-not-counted reasons are {list(reasons)}"
            )
        if listed_not_counted and (total != 0 or header != 0):
            errors.append(
                f"{where}: VisibilityPolicy {rid} listed-not-counted row counts "
                f"total={total} header={header}"
            )
        if not listed:
            if listed_not_counted:
                errors.append(f"{where}: VisibilityPolicy {rid} unlisted row must not be listed_not_counted")
            if visibility == "archived" and total != 0:
                errors.append(f"{where}: VisibilityPolicy {rid} archived must be uncounted (total {total})")
            if visibility == "overflow" and header != 0:
                errors.append(f"{where}: VisibilityPolicy {rid} overflow must have header zero (got {header})")
            if phase in HIDDEN_PHASES and total != 0:
                errors.append(f"{where}: VisibilityPolicy {rid} hidden phase {phase} counts {total}")
            if carried and total != 0:
                errors.append(f"{where}: VisibilityPolicy {rid} carried child counts {total}")
        else:
            if not listed_not_counted and phase != "active":
                errors.append(f"{where}: VisibilityPolicy {rid} listed phase {phase} must be listed_not_counted")
            if not listed_not_counted and visibility == "muted":
                errors.append(f"{where}: VisibilityPolicy {rid} muted must be listed_not_counted")
            if not listed_not_counted and req["quiet_task"]:
                errors.append(f"{where}: VisibilityPolicy {rid} quiet task must be listed_not_counted")
            if not listed_not_counted and req["server_known"] and total == 0:
                errors.append(f"{where}: VisibilityPolicy {rid} counted listed row has zero count")
        if req["bot_home"]:
            if visibility not in ("visible", "folded"):
                errors.append(f"{where}: VisibilityPolicy {rid} bot_home must be visible or folded")
            if state.countable_active(rid) and requests[rid]["counts"][req["slot"]] != 1:
                errors.append(f"{where}: VisibilityPolicy {rid} bot_home must count once on its slot")
    # UnknownNotZero: an unknown server count is reported as unknown, never 0.
    for rid in sorted(state.requests):
        if not state.requests[rid]["server_known"] and requests[rid]["reported"] != "unknown":
            errors.append(f"{where}: UnknownNotZero {rid} reported {requests[rid]['reported']!r}")
    return errors


def _resolve_path(document, path):
    node = document
    for part in path.split("."):
        if isinstance(node, dict) and part in node:
            node = node[part]
        elif isinstance(node, list) and part.isdigit() and int(part) < len(node):
            node = node[int(part)]
        else:
            raise KeyError(path)
    return node


def _replace_path(document, path, value):
    parts = path.split(".")
    node = document
    for part in parts[:-1]:
        node = node[part]
    node[parts[-1]] = value


def validate_known_differences(case, errors):
    marks = case.get("known_differences", [])
    expected = case["expected"]
    for index, mark in enumerate(marks):
        where = f"{case['name']} known_differences[{index}]"
        client = mark.get("client")
        if client not in CLIENTS:
            errors.append(f"{where}: unknown client {client!r}")
        if not isinstance(mark.get("decision"), str) or not mark["decision"]:
            errors.append(f"{where}: decision must be non-empty")
        if not isinstance(mark.get("why"), str) or not mark["why"]:
            errors.append(f"{where}: why must be non-empty")
        sources = mark.get("source")
        if not isinstance(sources, list) or not sources:
            errors.append(f"{where}: source must be a non-empty list")
        else:
            for ref in sources:
                problem = check_source_ref(ref)
                if problem:
                    errors.append(f"{where}: {problem}")
        replace = mark.get("replace")
        if not isinstance(replace, dict) or not replace:
            errors.append(f"{where}: replace must be a non-empty object")
            continue
        for path, value in replace.items():
            try:
                current = _resolve_path(expected, path)
            except KeyError:
                errors.append(f"{where}: replace path {path!r} does not exist in expected")
                continue
            if current == value:
                errors.append(f"{where}: replace path {path!r} changes nothing")


def validate_case(case, errors):
    name = case.get("name", "<unnamed>")
    for ref in case.get("source", []):
        problem = check_source_ref(ref)
        if problem:
            errors.append(f"{name}: {problem}")
    validate_known_differences(case, errors)
    try:
        state = State(case)
    except ReplayError as exc:
        errors.append(f"{name}: initial state invalid: {exc}")
        return
    checkpoints = {}
    checkpoint_expected_names = set()
    for index, event in enumerate(case["events"]):
        where = f"{name} event {index} ({event.get('type')})"
        try:
            state.apply(event)
        except ReplayError as exc:
            errors.append(f"{where}: {exc}")
            return
        summary = state.summary()
        errors.extend(check_invariants(state, summary, where))
        checkpoint = event.get("checkpoint")
        if checkpoint is not None:
            if checkpoint in checkpoints:
                errors.append(f"{where}: duplicate checkpoint {checkpoint}")
            checkpoints[checkpoint] = summary
            checkpoint_expected_names.add(checkpoint)
    final = state.summary()
    errors.extend(check_invariants(state, final, f"{name} final"))
    expected = case["expected"]
    for key in ("converged", "requests", "surface_totals", "totals"):
        if key not in expected:
            errors.append(f"{name}: expected missing {key}")
        elif expected[key] != final[key]:
            errors.append(f"{name}: expected.{key} {expected[key]!r} != replayed {final[key]!r}")
    if "counts_view" in final:
        if "counts_view" not in expected:
            errors.append(f"{name}: expected missing counts_view")
        elif expected["counts_view"] != final["counts_view"]:
            errors.append(
                f"{name}: expected.counts_view {expected['counts_view']!r} != replayed {final['counts_view']!r}"
            )
    elif "counts_view" in expected:
        errors.append(f"{name}: expected counts_view but initial has none")
    # The expected summary itself must satisfy the U8 invariants (catches tampered expectations).
    expected_summary = {key: expected[key] for key in ("converged", "requests", "surface_totals", "totals") if key in expected}
    if set(expected_summary.get("requests", {})) == set(state.requests):
        errors.extend(check_invariants(state, expected_summary, f"{name} expected"))
    # Checkpoint expectations: exact checkpoint set and every provided field.
    expected_checkpoints = expected.get("checkpoints", {})
    if set(expected_checkpoints) != checkpoint_expected_names:
        errors.append(
            f"{name}: expected checkpoints {sorted(expected_checkpoints)} != event checkpoints "
            f"{sorted(checkpoint_expected_names)}"
        )
    for checkpoint, expectation in expected_checkpoints.items():
        if checkpoint not in checkpoints:
            continue
        observed = checkpoints[checkpoint]
        if "surface_totals" in expectation:
            for key, value in expectation["surface_totals"].items():
                if observed["surface_totals"].get(key) != value:
                    errors.append(
                        f"{name} checkpoint {checkpoint}: surface_totals.{key} {value!r} != "
                        f"{observed['surface_totals'].get(key)!r}"
                    )
        if "requests" in expectation:
            for rid, fields in expectation["requests"].items():
                if rid not in observed["requests"]:
                    errors.append(f"{name} checkpoint {checkpoint}: unknown request {rid!r}")
                    continue
                for key, value in fields.items():
                    if observed["requests"][rid].get(key) != value:
                        errors.append(
                            f"{name} checkpoint {checkpoint}: requests.{rid}.{key} {value!r} != "
                            f"{observed['requests'][rid].get(key)!r}"
                        )


def known_difference_counts(document):
    """The number of known_differences marks per client in a document."""
    counts = {client: 0 for client in CLIENTS}
    cases = document.get("cases", []) if isinstance(document, dict) else []
    for case in cases:
        if not isinstance(case, dict):
            continue
        for mark in case.get("known_differences", []):
            if isinstance(mark, dict) and mark.get("client") in counts:
                counts[mark["client"]] += 1
    return counts


def validate_baseline(baseline):
    errors = []
    if not isinstance(baseline, dict):
        return ["known_differences baseline must be an object"]
    if set(baseline) != {"version", "by_client"}:
        errors.append(f"known_differences baseline keys must be version and by_client, got {sorted(baseline)}")
    if baseline.get("version") != 1:
        errors.append(f"known_differences baseline version must be 1, got {baseline.get('version')!r}")
    by_client = baseline.get("by_client")
    if not isinstance(by_client, dict):
        errors.append("known_differences baseline by_client must be an object")
        return errors
    if set(by_client) != set(CLIENTS):
        missing = sorted(set(CLIENTS) - set(by_client))
        extra = sorted(set(by_client) - set(CLIENTS))
        if missing:
            errors.append(f"known_differences baseline missing clients: {missing}")
        if extra:
            errors.append(f"known_differences baseline unknown clients: {extra}")
    for client in CLIENTS:
        value = by_client.get(client)
        if isinstance(value, bool) or not isinstance(value, int) or value < 0:
            errors.append(f"known_differences baseline {client} must be a non-negative integer, got {value!r}")
    return errors


def baseline_problems(document, baseline, base_baseline_value=None):
    """The known_differences baseline only goes down: actual marks must equal the checked-in per-client baseline,
    and the baseline must never rise against the base commit."""
    errors = validate_baseline(baseline)
    if errors:
        return errors
    actual = known_difference_counts(document)
    stated = baseline["by_client"]
    for client in CLIENTS:
        if actual[client] > stated[client]:
            errors.append(
                f"known_differences baseline exceeded: {client} has {actual[client]} marks, "
                f"baseline allows {stated[client]}"
            )
        elif actual[client] < stated[client]:
            errors.append(
                f"known_differences below baseline: {client} has {actual[client]} marks, baseline says "
                f"{stated[client]}; lower the baseline in the same change"
            )
    if base_baseline_value is not None:
        base_errors = validate_baseline(base_baseline_value)
        if base_errors:
            errors.extend(f"base {error}" for error in base_errors)
        else:
            base_stated = base_baseline_value["by_client"]
            for client in CLIENTS:
                if stated[client] > base_stated[client]:
                    errors.append(
                        f"known_differences baseline may only go down: {client} "
                        f"{base_stated[client]} -> {stated[client]}"
                    )
    return errors


def _git(root, *args):
    return subprocess.run(["git", *args], cwd=root, capture_output=True, text=True, timeout=60)


def base_baseline(root=ROOT):
    """The baseline at the base commit (CI_BASE_SHA, else the merge base with origin's default branch), or None
    when no base ref resolves or the file did not exist there. A base commit that exists but whose tree or file
    cannot be read is an error, never treated as 'new there'."""
    base = os.environ.get("CI_BASE_SHA", "").strip()
    if not base:
        for ref in ("refs/remotes/origin/HEAD", "refs/remotes/origin/main"):
            merge = _git(root, "merge-base", "HEAD", ref)
            if merge.returncode == 0:
                base = merge.stdout.strip()
                break
    if not base:
        return None
    listed = _git(root, "ls-tree", "-z", "--full-tree", base, "--", BASELINE_REL)
    if listed.returncode != 0:
        raise RuntimeError(f"cannot read the tree of the base commit {base}: {listed.stderr.strip()}")
    if not any(entry.partition("\t")[2] == BASELINE_REL for entry in listed.stdout.split("\0")):
        return None
    shown = _git(root, "show", f"{base}:{BASELINE_REL}")
    if shown.returncode != 0:
        raise RuntimeError(f"cannot read {base}:{BASELINE_REL}: {shown.stderr.strip()}")
    return json.loads(shown.stdout)


def validate_document(document, schema_validator, schema, schema_name="schema.json", baseline=None,
                      base_baseline_value=None):
    errors = list(schema_validator.errors(schema, document, schema_name))
    cases = document.get("cases", []) if isinstance(document, dict) else []
    names = [case.get("name") for case in cases if isinstance(case, dict)]
    if len(names) != len(set(names)):
        errors.append("duplicate case names")
    if sorted(names) != sorted(REQUIRED_CASES):
        errors.append(f"case names {sorted(names)} != required {sorted(REQUIRED_CASES)}")
    for case in cases:
        if isinstance(case, dict):
            validate_case(case, errors)
    if baseline is not None:
        errors.extend(baseline_problems(document, baseline, base_baseline_value))
    return errors


class NeedsYouU8FixtureTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schema = json.loads(SCHEMA_PATH.read_text(encoding="utf-8"))
        cls.document = json.loads(CASES_PATH.read_text(encoding="utf-8"))
        cls.baseline = json.loads(BASELINE_PATH.read_text(encoding="utf-8"))
        cls.validator = ext.Validator({SCHEMA_PATH.name: cls.schema})
        cls.cases = {case["name"]: case for case in cls.document["cases"]}

    def tampered(self):
        return copy.deepcopy(self.document)

    def case(self, document, name):
        return next(case for case in document["cases"] if case["name"] == name)

    def test_files_exist(self):
        self.assertTrue(README_PATH.is_file())
        self.assertTrue(SCHEMA_PATH.is_file())
        self.assertTrue(CASES_PATH.is_file())
        self.assertTrue(BASELINE_PATH.is_file())

    def test_document_matches_schema(self):
        errors = self.validator.errors(self.schema, self.document, SCHEMA_PATH.name)
        self.assertEqual(errors, [])

    def test_all_twenty_four_scenarios_present_once(self):
        self.assertEqual(len(REQUIRED_CASES), 24)
        names = [case["name"] for case in self.document["cases"]]
        self.assertEqual(len(names), len(REQUIRED_CASES))
        self.assertEqual(sorted(names), sorted(REQUIRED_CASES))
        self.assertEqual(len(set(names)), len(names))

    def test_every_case_replays_to_expected_contract(self):
        errors = validate_document(self.document, self.validator, self.schema, SCHEMA_PATH.name,
                                   self.baseline, base_baseline())
        self.assertEqual(errors, [])

    def test_known_differences_cover_client_drift_without_server(self):
        actual = known_difference_counts(self.document)
        self.assertEqual(actual["server"], 0)
        self.assertEqual(actual["web"], 0)
        self.assertEqual(actual, self.baseline["by_client"])

    def test_all_sources_exist_and_lines_are_in_range(self):
        checked = 0
        for case in self.document["cases"]:
            for ref in case["source"]:
                self.assertIsNone(check_source_ref(ref), ref)
                checked += 1
            for mark in case.get("known_differences", []):
                for ref in mark["source"]:
                    self.assertIsNone(check_source_ref(ref), ref)
                    checked += 1
        self.assertEqual(checked, 136)

    def state_from_events(self, events, mutate=None):
        case = copy.deepcopy(self.cases["unsupervised_failed_start_counted"])
        if mutate is not None:
            mutate(case)
        case["events"] = events
        state = State(case)
        for event in events:
            state.apply(event)
        return state

    def test_can_wait_is_listed_not_counted_and_archived_overrides(self):
        case = copy.deepcopy(self.cases["can_wait_suppressed"])
        state = State(case)
        for event in case["events"]:
            state.apply(event)
        self.assertEqual(state.requests["r1"]["phase"], "can_wait")
        self.assertTrue(state.listed("r1"))
        self.assertFalse(state.countable_active("r1"))
        self.assertTrue(state.listed_not_counted("r1"))
        self.assertEqual(state.listed_not_counted_reasons("r1"), ("can_wait",))
        self.assertEqual(state.total_count("r1"), 0)
        summary = state.summary()
        self.assertTrue(summary["requests"]["r1"]["listed"])
        self.assertTrue(summary["requests"]["r1"]["listed_not_counted"])
        self.assertEqual(summary["requests"]["r1"]["total_count"], 0)
        self.assertEqual(summary["totals"]["listed"], 2)
        self.assertEqual(summary["totals"]["listed_not_counted"], 1)
        self.assertEqual(check_invariants(state, summary, "can_wait listed"), [])

        archived = self.state_from_events([
            {"type": "server_update", "request": "r1", "field": "phase", "value": "can_wait"},
            {"type": "server_update", "request": "r1", "field": "visibility", "value": "archived"},
        ])
        self.assertEqual(archived.requests["r1"]["phase"], "can_wait")
        self.assertEqual(archived.requests["r1"]["visibility"], "archived")
        self.assertFalse(archived.listed("r1"))
        self.assertFalse(archived.listed_not_counted("r1"))
        self.assertEqual(archived.total_count("r1"), 0)
        self.assertEqual(archived.header_count("r1"), 0)
        self.assertEqual(check_invariants(archived, archived.summary(), "can_wait archived"), [])

        overflow = self.state_from_events([
            {"type": "server_update", "request": "r1", "field": "phase", "value": "can_wait"},
            {"type": "server_update", "request": "r1", "field": "visibility", "value": "overflow"},
        ])
        self.assertFalse(overflow.listed("r1"))
        self.assertFalse(overflow.listed_not_counted("r1"))
        self.assertEqual(overflow.total_count("r1"), 0)
        self.assertEqual(overflow.header_count("r1"), 0)
        self.assertEqual(check_invariants(overflow, overflow.summary(), "can_wait overflow"), [])

    def test_tamper_can_wait_hidden_row_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "can_wait_suppressed")
        case["expected"]["requests"]["r1"]["listed"] = False
        case["expected"]["requests"]["r1"]["listed_not_counted"] = False
        case["expected"]["totals"]["listed"] = 1
        case["expected"]["totals"]["listed_not_counted"] = 0
        checkpoint = case["expected"]["checkpoints"]["after_can_wait"]["requests"]["r1"]
        checkpoint["listed"] = False
        checkpoint["listed_not_counted"] = False
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("VisibilityPolicy" in error for error in errors), errors)
        self.assertTrue(any("can_wait_suppressed" in error and "listed" in error for error in errors), errors)

    def test_documented_listed_not_counted_reasons(self):
        for case_name, phase in (
            ("muted_listed_not_counted", "active"),
            ("can_wait_suppressed", "can_wait"),
            ("briefing_held_suppressed", "briefing_held"),
        ):
            expected = self.cases[case_name]["expected"]["requests"]["r1"]
            self.assertEqual(expected["phase"], phase, case_name)
            self.assertTrue(expected["listed"], case_name)
            self.assertTrue(expected["listed_not_counted"], case_name)
            self.assertEqual(expected["total_count"], 0, case_name)
        quiet_checkpoint = self.cases["quiet_task_supervisor_routing"]["expected"]["checkpoints"][
            "after_quiet_active"
        ]["requests"]["r1"]
        self.assertEqual(quiet_checkpoint["phase"], "active")
        self.assertTrue(quiet_checkpoint["listed"])
        self.assertTrue(quiet_checkpoint["listed_not_counted"])
        self.assertEqual(quiet_checkpoint["total_count"], 0)

        muted = self.state_from_events([
            {"type": "server_update", "request": "r1", "field": "visibility", "value": "muted"},
        ])
        self.assertTrue(muted.listed("r1"))
        self.assertTrue(muted.listed_not_counted("r1"))
        self.assertEqual(muted.listed_not_counted_reasons("r1"), ("muted",))
        self.assertEqual(muted.total_count("r1"), 0)
        self.assertEqual(check_invariants(muted, muted.summary(), "muted"), [])

        def make_quiet(case):
            case["initial"]["requests"][0]["quiet_task"] = True

        quiet = self.state_from_events([], mutate=make_quiet)
        self.assertTrue(quiet.listed("r1"))
        self.assertTrue(quiet.listed_not_counted("r1"))
        self.assertEqual(quiet.listed_not_counted_reasons("r1"), ("quiet_task",))
        self.assertEqual(quiet.total_count("r1"), 0)
        self.assertEqual(check_invariants(quiet, quiet.summary(), "quiet_task"), [])

        for phase in ("can_wait", "briefing_held"):
            state = self.state_from_events([
                {"type": "server_update", "request": "r1", "field": "phase", "value": phase},
            ])
            self.assertTrue(state.listed("r1"), phase)
            self.assertTrue(state.listed_not_counted("r1"), phase)
            self.assertEqual(state.listed_not_counted_reasons("r1"), (phase,))
            self.assertEqual(state.total_count("r1"), 0, phase)
            self.assertEqual(check_invariants(state, state.summary(), phase), [])

        for phase in ("deferred", "dismissed", "parked", "superseded", "supervisor_held", "resolved"):
            state = self.state_from_events([
                {"type": "server_update", "request": "r1", "field": "phase", "value": phase},
            ])
            self.assertFalse(state.listed("r1"), phase)
            self.assertFalse(state.listed_not_counted("r1"), phase)
            self.assertEqual(state.total_count("r1"), 0, phase)
            self.assertEqual(check_invariants(state, state.summary(), phase), [])

        muted_dismissed = self.state_from_events([
            {"type": "server_update", "request": "r1", "field": "visibility", "value": "muted"},
            {"type": "server_update", "request": "r1", "field": "phase", "value": "dismissed"},
        ])
        self.assertFalse(muted_dismissed.listed("r1"))
        self.assertFalse(muted_dismissed.listed_not_counted("r1"))
        self.assertEqual(check_invariants(muted_dismissed, muted_dismissed.summary(), "muted dismissed"), [])

        for visibility in ("archived", "overflow"):
            for phase in ("active", "can_wait"):
                events = []
                if phase != "active":
                    events.append({"type": "server_update", "request": "r1", "field": "phase", "value": phase})
                events.append({"type": "server_update", "request": "r1", "field": "visibility", "value": visibility})
                state = self.state_from_events(events)
                self.assertFalse(state.listed("r1"), (visibility, phase))
                self.assertFalse(state.listed_not_counted("r1"), (visibility, phase))
                self.assertEqual(state.header_count("r1"), 0, (visibility, phase))
                self.assertEqual(check_invariants(state, state.summary(), f"{visibility} {phase}"), [])

    def test_push_snapshot_is_replayed(self):
        push_cases = {
            case["name"]
            for case in self.document["cases"]
            if any(event["type"] == "push_snapshot" for event in case["events"])
        }
        self.assertEqual(push_cases, {"push_snapshot_converges", "stale_push_generation_fenced"})
        fresh = State(self.cases["push_snapshot_converges"])
        for event in self.cases["push_snapshot_converges"]["events"]:
            fresh.apply(event)
        self.assertTrue(fresh.converged())
        self.assertEqual(fresh.applied_generation, 1)
        self.assertEqual(fresh.generation, 1)
        self.assertEqual(fresh.client_view["r1"], "active")
        stale = State(self.cases["stale_push_generation_fenced"])
        for event in self.cases["stale_push_generation_fenced"]["events"]:
            stale.apply(event)
        self.assertTrue(stale.converged())
        self.assertEqual(stale.applied_generation, 1)
        self.assertEqual(stale.generation, 1)
        self.assertEqual(stale.client_view["r1"], "dismissed")
        self.assertTrue(stale.fenced["r1"])

    def test_contract_clauses_are_covered(self):
        clauses = set()
        for case in self.document["cases"]:
            clauses.update(case["contract"])
        self.assertEqual(
            clauses,
            {
                "U8-CONSERVATION",
                "U8-EXCLUSIVITY",
                "U8-SUPPRESSED-ZERO",
                "U8-SINGLE-SOURCE",
                "U8-CONVERGENCE",
                "U8-PARENT-CHILD-ONCE",
                "U8-PIPELINE-ONCE",
                "U8-SCOPE-DISJOINT",
                "U8-LISTED-NOT-COUNTED",
                "U8-UNKNOWN-NOT-ZERO",
            },
        )

    def test_tamper_double_count_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "main_tray_and_badge_scope_partition")
        case["expected"]["requests"]["r1"]["counts"]["main_badge"] = 1
        case["expected"]["requests"]["r1"]["total_count"] = 2
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("NoDoubleCount" in error for error in errors), errors)

    def test_tamper_dropped_conservation_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "unsupervised_failed_start_counted")
        req = case["expected"]["requests"]["r1"]
        req["counts"] = {key: 0 for key in req["counts"]}
        req["total_count"] = 0
        req["header_count"] = 0
        req["reported"] = 0
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("ConservationAtConvergence" in error for error in errors), errors)

    def test_tamper_suppressed_nonzero_count_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "briefing_held_suppressed")
        req = case["expected"]["requests"]["r1"]
        req["counts"]["main_tray"] = 1
        req["total_count"] = 1
        req["header_count"] = 1
        req["reported"] = 1
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("SuppressedZero" in error for error in errors), errors)

    def test_tamper_missing_field_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "unsupervised_failed_start_counted")
        del case["expected"]["surface_totals"]
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("surface_totals" in error for error in errors), errors)

    def test_tamper_unknown_surface_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "unsupervised_failed_start_counted")
        case["expected"]["requests"]["r1"]["counts"]["unknown_surface"] = 1
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("unknown_surface" in error or "additional" in error for error in errors), errors)
        document = self.tampered()
        case = self.case(document, "unsupervised_failed_start_counted")
        case["events"][0]["field"] = "unknown_surface"
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(errors)

    def test_tamper_stale_resurrection_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "stale_snapshot_generation_fenced")
        case["expected"]["requests"]["r1"]["client_view"] = "active"
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("NoStaleResurrection" in error for error in errors), errors)

    def test_tamper_scope_leak_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "main_and_direction_scope_disjoint")
        req = case["expected"]["requests"]["r1"]
        req["counts"]["d1_tree"] = 1
        req["total_count"] = 2
        req["header_count"] = 2
        req["reported"] = 2
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("ScopeDisjoint" in error for error in errors), errors)

    def test_tamper_known_difference_shape_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "supervised_failed_start_suppressed")
        mark = case["known_differences"][0]
        mark["client"] = "desktop"
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("desktop" in error or "client" in error for error in errors), errors)
        document = self.tampered()
        case = self.case(document, "supervised_failed_start_suppressed")
        mark = case["known_differences"][0]
        mark["replace"] = {"requests.r1.total_count": case["expected"]["requests"]["r1"]["total_count"]}
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("changes nothing" in error for error in errors), errors)

    def test_known_differences_baseline_is_valid_and_only_goes_down(self):
        self.assertEqual(validate_baseline(self.baseline), [])
        self.assertEqual(baseline_problems(self.document, self.baseline, base_baseline()), [])

    def test_tamper_new_known_difference_is_rejected_by_baseline(self):
        document = self.tampered()
        case = self.case(document, "supervised_failed_start_suppressed")
        mark = case["known_differences"][0]
        case["known_differences"].append(copy.deepcopy(mark))
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name,
                                   self.baseline, None)
        self.assertTrue(any("baseline exceeded" in error for error in errors), errors)

    def test_removing_a_known_difference_requires_lowering_the_baseline(self):
        document = self.tampered()
        case = self.case(document, "supervised_failed_start_suppressed")
        removed = case["known_differences"].pop(0)
        errors = baseline_problems(document, self.baseline)
        self.assertTrue(any("below baseline" in error for error in errors), errors)
        lowered = copy.deepcopy(self.baseline)
        lowered["by_client"][removed["client"]] -= 1
        self.assertEqual(baseline_problems(document, lowered), [])

    def test_baseline_cannot_rise_against_the_base_commit(self):
        raised = copy.deepcopy(self.baseline)
        raised["by_client"]["android"] += 1
        errors = baseline_problems(self.document, raised, self.baseline)
        self.assertTrue(any("may only go down" in error for error in errors), errors)

    def test_tamper_known_differences_baseline_shape_is_rejected(self):
        for mutate, word in (
            (lambda b: b.update(version=2), "version"),
            (lambda b: b["by_client"].pop("web"), "missing"),
            (lambda b: b["by_client"].update(desktop=1), "unknown"),
            (lambda b: b["by_client"].update(apple=-1), "non-negative"),
            (lambda b: b["by_client"].update(android=True), "non-negative"),
        ):
            baseline = copy.deepcopy(self.baseline)
            mutate(baseline)
            errors = validate_baseline(baseline)
            self.assertTrue(any(word in error for error in errors), (word, errors))


class BaselineBaseTests(unittest.TestCase):
    def test_base_baseline_reads_the_file_at_the_base_commit(self):
        with tempfile.TemporaryDirectory() as directory, mock.patch.dict(os.environ, {"CI_BASE_SHA": ""}):
            root = Path(directory)

            def git(*args):
                subprocess.run(
                    ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", *args],
                    cwd=root, check=True, capture_output=True, timeout=60,
                )

            git("init", "-q")
            path = root / BASELINE_REL
            path.parent.mkdir(parents=True)
            path.write_text(json.dumps({"version": 1, "by_client": {
                "server": 0, "web": 0, "apple": 10, "android": 10, "harmony": 9,
            }}) + "\n", encoding="utf-8")
            git("add", ".")
            git("commit", "-q", "-m", "base baseline")
            base_sha = subprocess.run(
                ["git", "rev-parse", "HEAD"], cwd=root, check=True, capture_output=True, text=True,
            ).stdout.strip()
            path.write_text(json.dumps({"version": 1, "by_client": {
                "server": 0, "web": 0, "apple": 10, "android": 9, "harmony": 9,
            }}) + "\n", encoding="utf-8")
            git("add", ".")
            git("commit", "-q", "-m", "lower baseline")
            os.environ["CI_BASE_SHA"] = base_sha
            self.assertEqual(10, base_baseline(root)["by_client"]["android"])
            os.environ["CI_BASE_SHA"] = ""
            self.assertIsNone(base_baseline(root))


if __name__ == "__main__":
    unittest.main(verbosity=2)
