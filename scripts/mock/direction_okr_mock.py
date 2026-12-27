"""One direction's OKR board, and the task board that shows it as a card (#42208), MOCK_DIRECTION_OKR=1.

With MOCK_LEADERS=1 every direction answers GET /api/v1/modules/task-workspace/okr/directions/{id} with the same made-up
cycle and three metrics, shaped as the hub answers (server/internal/modules/task-workspace/okr/okrwire/api.go), and
GET /api/v1/modules/task-workspace/board has the first direction with one task. GET /mock/direction_okr says how many times the OKR route
was read since /mock/reset: `DirectionRowsUITests` checks that the app asks, since a board that never loads looks the same
as a direction without one.
"""
import os
from datetime import datetime, timedelta, timezone

MODE = os.environ.get("MOCK_DIRECTION_OKR", "")
MODULE = "module.task-workspace"
TASK = "todo_demo_working"  # core_tasks_mock.py


def _at(**ago):
    return (datetime.now(timezone.utc) - timedelta(**ago)).strftime("%Y-%m-%dT%H:%M:%SZ")


def _metric(lead, metric_id, title, unit, better, baseline, target, current, progress, status="not_achieved"):
    return {
        "metric": {"id": metric_id, "direction_id": lead, "title": title, "unit": unit, "direction": better,
                   "baseline": baseline, "target": target, "definition_version": "v1"},
        "primary_series_id": metric_id + "-main",
        "series": [{
            "series": {"id": metric_id + "-main", "metric_id": metric_id, "env_fingerprint": "ios", "role": "primary"},
            "baseline": baseline, "current": current, "net_change": round(current - baseline, 4),
            "verified_self": round(current - baseline, 4), "verified_external": 0, "unverified": 0,
            "progress_ratio": progress, "measurement_trust": "trusted", "target_status": status,
            "budget_status": "not_configured", "budget_anomaly": "none", "change_significance": "confirmed_change",
            "attribution_status": "verified_self", "current_observation_id": metric_id + "-1",
            "last_measured_at": _at(minutes=20), "freshness_state": "fresh", "collection_state": "active",
            "updated_at": _at(minutes=10)}],
    }


def _board(lead):
    # Just short of its target (the same number once rounded), on its way, and past it.
    metrics = [_metric(lead, "crash-free", "Crash-free sessions", "%", "higher_is_better", 98, 99.5, 99.46, 0.9733),
               _metric(lead, "cold-start", "Cold start P95", "ms", "lower_is_better", 2400, 1800, 2000, 0.6667),
               _metric(lead, "app-size", "App size", "MB", "lower_is_better", 188, 160, 158, 1.0714, "achieved")]
    return {
        "direction_id": lead, "tenure_id": "tenure-1", "controls_revision": 1,
        "controls": {"ui_visible": True, "target_accepted": True, "collection_authorized": True, "alerts_subscribed": False},
        "cycle": {"cycle": {"id": "cycle-1", "direction_id": lead, "tenure_id": "tenure-1", "title": "Stability sprint",
                            "objective": "Fewer crashes and a faster start.", "phase": "tracking", "status": "active",
                            "period_start": _at(days=20), "period_end": _at(days=-10), "revision": 1},
                  "metrics": [m["metric"] for m in metrics], "revision": 1, "updated_at": _at(hours=1)},
        "metrics": metrics,
    }


def register(d):
    d.help("MOCK_DIRECTION_OKR=1  with MOCK_LEADERS=1: each direction's OKR board and the task board it is a card on "
           "(#42208); GET /mock/direction_okr counts its reads")
    if MODE != "1" or not d.hub.MOCK_LEADERS:
        return
    state = {"reads": 0}

    def okr(h, req):
        lead = req.match["id"]
        if lead not in d.hub.MOCK_LEADERS:
            return h.send_json({"error": "no such direction", "code": "direction_not_found"}, 404)
        state["reads"] += 1
        return h.send_json(_board(lead))

    def board(h, req):
        # A direction with no task is not offered on the board, so the first one has one of MOCK_CORE_TASKS=1's.
        counts = {"needs_you": 0, "in_progress": 1, "pending_review": 0, "waiting": 0, "done": 0, "total": 1}
        lead = d.hub.MOCK_LEADERS[0]
        return h.send_json({
            "status_groups": [{"key": "in_progress", "total_count": 1, "visible_count": 1, "entries": [{"todo_id": TASK}]}],
            "direction_groups": [{"direction_id": lead, "label": d.hub.MOCK_DIRECTION_NAMES.get(lead, ""),
                                  "counts": counts, "todo_ids": [TASK]}],
            "pending_decisions": [], "sidebar_tree": [], "counts": {"in_progress": 1, "open_total": 1}})

    def announce():
        """The roster's own module flags, which the iPhone reads before the hello's (TasksDiscovery.module)."""
        state["reads"] = 0
        for manager in d.hub.MANAGERS["list"]:
            flags = manager.setdefault("module_features", ["modules"])
            if MODULE not in flags:
                flags.append(MODULE)

    d.feature("modules", MODULE)
    d.route("GET", r"/api/v1/modules/task-workspace/okr/directions/(?P<id>[^/]+)", okr)
    d.route("GET", "/api/v1/modules/task-workspace/board", board)
    d.route("GET", "/mock/direction_okr", lambda h, req: h.send_json(state))
    announce()
    d.on_reset(announce)
