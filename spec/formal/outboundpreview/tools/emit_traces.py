#!/usr/bin/env python3
"""Deterministic fixture-model reference traces for OutboundPreviewU1.

These JSONL traces are deterministic fixture-model reference traces derived from
the bounded TLA+ model's initial profiles and transition guards. They are NOT
production Go server traces and claim no production trace refinement; the Go
server trace export lands in PR 3 alongside the unified server preview.

Usage:
  emit_traces.py [--trace-dir DIR] [--write|--check]
Exit 0 when --write succeeds or --check finds every committed trace byte-identical.
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

TOOLS_DIR = Path(__file__).resolve().parent
MODULE_DIR = TOOLS_DIR.parent


def base_state(**overrides):
    state = {
        "channel": "message_send",
        "surface": "feed_message",
        "client": "web",
        "bodyLen": 120,
        "previewState": "full",
        "truncationReason": "none",
        "originalRunes": 0,
        "requiresReview": False,
        "outward": True,
        "editable": False,
        "senderOptions": False,
        "shown": False,
        "expanded": False,
        "confirmedFull": False,
        "entry": "card",
        "previewSource": "canonical",
        "sendMode": "card",
        "edited": False,
        "appliedText": "none",
        "rev": "r2",
        "submittedRev": "missing",
        "appliedRev": "none",
        "decision": "none",
        "records": 0,
    }
    unknown = set(overrides) - set(state)
    if unknown:
        raise ValueError(f"unknown state fields: {sorted(unknown)}")
    state.update(overrides)
    return state


PROFILES = {
    "web_short": base_state(),
    "web_editable": base_state(bodyLen=500, editable=True),
    "larkx_truncated_quick": base_state(
        channel="larkx_send", surface="feishu_card", client="server",
        bodyLen=8001, previewState="truncated", truncationReason="preview_cap",
        originalRunes=8001, entry="quick",
    ),
    "truncated_no_card": base_state(
        channel="larkx_send", surface="notification", client="apple",
        bodyLen=1200, previewState="truncated", truncationReason="transport_cap",
        originalRunes=1200, entry="card",
    ),
    "larkx_dm": base_state(
        channel="larkx_send_dm", surface="feishu_card", client="server",
        bodyLen=300, senderOptions=True, entry="quick",
    ),
}


def can_view(state):
    return state["previewState"] != "absent" or state["editable"]


def apply_action(state, action):
    state = json.loads(json.dumps(state))
    if action == "Wait":
        return state
    if action == "ViewBody":
        assert state["decision"] == "none" and not state["shown"] and can_view(state)
        state["shown"] = True
    elif action == "Expand":
        assert state["decision"] == "none" and not state["expanded"] and can_view(state)
        state["expanded"] = True
        state["shown"] = True
    elif action == "EditText":
        assert state["decision"] == "none" and state["editable"] and not state["edited"]
        state["edited"] = True
    elif action.startswith("SubmitRevision"):
        assert state["decision"] == "none"
        if action == "SubmitRevision(r1)":
            state["submittedRev"] = "r1"
        elif action == "SubmitRevision(r2)":
            state["submittedRev"] = "r2"
        elif action == "SubmitRevision(unknown)":
            state["submittedRev"] = "unknown"
        elif action == "SubmitRevision(missing)":
            state["submittedRev"] = "missing"
        else:
            raise ValueError(f"unknown SubmitRevision action {action}")
    elif action == "ApproveCard":
        assert state["decision"] == "none" and state["records"] == 0
        assert state["entry"] in ("card", "open") and state["shown"]
        assert state["submittedRev"] in ("r1", "r2") and state["submittedRev"] == state["rev"]
        state["decision"] = "approve"
        state["records"] = 1
        state["appliedText"] = "edited" if state["edited"] else "original"
        state["appliedRev"] = state["submittedRev"]
        state["sendMode"] = "card"
    elif action == "DropPreview":
        assert state["decision"] == "none" and state["previewState"] != "absent"
        state["previewState"] = "absent"
        state["truncationReason"] = "none"
        state["originalRunes"] = 0
        state["previewSource"] = "canonical" if state["editable"] else "summary"
        state["shown"] = False
        state["expanded"] = False
        state["confirmedFull"] = False
        if state["outward"] and not state["editable"]:
            state["requiresReview"] = True
    else:
        raise ValueError(f"unsupported reference action {action}")
    return state


SCENARIOS = [
    ("short_full_web_approve", "web_short",
     ["ViewBody", "SubmitRevision(r2)", "ApproveCard"]),
    ("long_folded_expand_approve", "web_editable",
     ["Expand", "SubmitRevision(r2)", "ApproveCard"]),
    ("edited_revision_apply", "web_editable",
     ["ViewBody", "EditText", "SubmitRevision(r2)", "ApproveCard"]),
    ("truncated_quick_blocked", "larkx_truncated_quick", ["ViewBody"]),
    ("truncated_no_card_and_auto_blocked", "truncated_no_card",
     ["ViewBody", "SubmitRevision(r2)"]),
    ("stale_revision_pending", "web_short", ["SubmitRevision(r1)"]),
    ("drop_preview_review_floor", "web_short", ["DropPreview"]),
    ("sender_options_pending", "larkx_dm", ["ViewBody"]),
]


def base_action(action):
    return action.split("(", 1)[0]


def render_scenario(name, profile, actions):
    state = PROFILES[profile]
    rows = [{"scenario": name, "seq": 0, "actions": [], "state": state}]
    for seq, action in enumerate(actions, 1):
        state = apply_action(state, action)
        rows.append({
            "scenario": name,
            "seq": seq,
            "actions": [base_action(action)],
            "state": state,
        })
    return "".join(json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n" for row in rows)


def render_all():
    files = {}
    for name, profile, actions in SCENARIOS:
        files[f"{name}.jsonl"] = render_scenario(name, profile, actions)
    return files


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--trace-dir", type=Path, default=MODULE_DIR / "traces")
    mode = ap.add_mutually_exclusive_group(required=True)
    mode.add_argument("--write", action="store_true")
    mode.add_argument("--check", action="store_true")
    args = ap.parse_args()
    files = render_all()
    if args.check:
        problems = []
        existing = {p.name for p in args.trace_dir.glob("*.jsonl")}
        if existing != set(files):
            problems.append(f"trace files {sorted(existing)} != expected {sorted(files)}")
        for name, text in sorted(files.items()):
            path = args.trace_dir / name
            if not path.is_file():
                problems.append(f"missing trace {name}")
            elif path.read_text(encoding="utf-8") != text:
                problems.append(f"trace {name} is not byte-identical to the deterministic fixture model")
        if problems:
            for problem in problems:
                print(f"FAIL: {problem}", file=sys.stderr)
            return 1
        print(f"PASS: {len(files)} fixture-model reference traces match the deterministic model byte-for-byte")
        return 0
    args.trace_dir.mkdir(parents=True, exist_ok=True)
    for name, text in sorted(files.items()):
        (args.trace_dir / name).write_text(text, encoding="utf-8")
    print(f"wrote {len(files)} fixture-model reference traces to {args.trace_dir}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
