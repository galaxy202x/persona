"""A Feishu meeting the owner picks for the meeting bot to join (schema/wire/lark-meeting-join.schema.json; the web's
Meetings page, docs/web/web.md "Meetings", Feishu meeting).

MOCK_LARK_MEETING_JOIN=1 lists the `lark_meeting_join` feature and answers its routes; any other value names the join
mode to start with (MOCK_LARK_MEETING_JOIN=waiting). Off, the hub answers as one from before: no feature, no routes.

  GET  /api/v1/meetings/lark/upcoming         the owner's Feishu meetings going on or in the next 12 hours (made up,
                                              around now), or the calendar's state: needs_grant, unavailable, failed
                                              (502 lark_calendar_failed), off (409 lark_meeting_join_off)
  POST /api/v1/meetings/lark/calendar-grant   a made-up authorization link; the calendar reads as allowed `grant_after`
                                              seconds later (3), as if the owner allowed it in Feishu
  POST /api/v1/meetings/lark/join             the number checked as the hub checks it (9 digits, spaces or dashes, or a
                                              /j/<digits> link; else 400 invalid_meeting_no), then by `join`: joined (a
                                              recording by the "lark" device, uploaded through the mock's own route so
                                              it lists as recording now and opens), waiting (until start=), failed
                                              (`reason`, worded in the request's language), password (2468 joins, any
                                              other is password_wrong, none password_required), off (409)
  GET  /api/v1/meetings/lark/join/{id}        the join as it is now; 404 for one the hub does not track
  POST /api/v1/recordings/{id}/stop           a waiting join's stop cancels the wait ({"state": "ended"}); any other
                                              recording is recording_stop_mock.py's
  POST /api/v1/bots/feishu/meetings/configure the meeting permissions: ok, or with `permissions=apply` an apply link

GET /mock/lark-meeting-join?calendar=…&join=…&reason=…&delay=<s>&calendar_delay=<s>&grant_after=<s>&permissions=ok|apply
&feature=0|1&start=1 sets the mode (start=1 starts every waiting meeting: its next read says joined) and answers it with
the joins asked so far. /mock/reset puts the defaults back and forgets the bot's recordings.
"""
import functools
import json
import os
import re
import threading
from pathlib import Path
import time
import uuid
from datetime import datetime, timedelta, timezone
from urllib.request import Request, urlopen

HELP = ("MOCK_LARK_MEETING_JOIN=1|<join mode>  the Feishu meeting bot joins a meeting the owner picks "
        "(/api/v1/meetings/lark/…; GET /mock/lark-meeting-join?calendar=&join=&reason=)")
ENV = os.environ.get("MOCK_LARK_MEETING_JOIN", "")
HUB = None  # mock_hub.py's globals (mock_domains.Hub), from register

CALENDARS = ("ready", "empty", "needs_grant", "unavailable", "failed", "off")
JOINS = ("joined", "waiting", "failed", "password", "off", "invalid")
REASONS = ("not_started", "meeting_not_found", "bot_busy", "meeting_full", "meeting_locked", "not_allowed", "security_blocked",
           "password_required", "password_wrong", "password_attempts", "agents_not_allowed", "no_permission",
           "meeting_unavailable", "rate_limited", "not_started_timeout", "join_failed")
PASSWORD = "2468"
LOCK = threading.Lock()


def defaults():
    join = ENV if ENV in JOINS else "joined"
    return {"feature": True, "calendar": "ready", "join": join, "reason": "agents_not_allowed", "delay": 0.0,
            "calendar_delay": 0.0, "grant_after": 3.0, "permissions": "ok", "granted_at": 0.0}


MODE = defaults()
ASKED = []  # the join requests, in order
WAITS = {}  # join id -> {"state", "title", "give_up_at", "started"}
MADE = []  # the bot's recordings, forgotten again by /mock/reset

# The hub's own words (server/internal/i18n/locales/<lang>/hub-meeting_join.json), in the request's language, so the
# screenshots show what a real hub says.
CATALOG = Path(__file__).resolve().parents[2] / "server" / "internal" / "i18n" / "locales"


@functools.lru_cache(maxsize=None)
def catalog(lang):
    return json.loads((CATALOG / lang / "hub-meeting_join.json").read_text(encoding="utf-8"))


def words(h, reason):
    lang = (h.headers.get("Accept-Language") or "en").split(",")[0].strip().lower()
    table = catalog("zh-Hans" if lang.startswith("zh") else "ja" if lang.startswith("ja") else "en")
    return table.get(f"reason_{reason}", table["reason_join_failed"])


def iso(t):
    return t.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def events():
    """Made-up meetings around now: one going on (someone else's), two later today (one private)."""
    now = datetime.now(timezone.utc).replace(second=0, microsecond=0)
    slot = now - timedelta(minutes=now.minute % 30)
    return [
        {"event_id": "a1b2c3d4-0000-4000-8000-000000000001_1765785600", "title": "Weekly product sync", "start": iso(slot),
         "end": iso(slot + timedelta(hours=1)), "meeting_no": "123456789", "is_organizer": False, "organizer_name": "Alex Doe",
         "in_progress": True, "private": False},
        {"event_id": "b2c3d4e5-0000-4000-8000-000000000002_0", "title": "Design review", "start": iso(slot + timedelta(hours=2)),
         "end": iso(slot + timedelta(hours=3)), "meeting_no": "987654321", "is_organizer": True, "in_progress": False, "private": False},
        {"event_id": "c3d4e5f6-0000-4000-8000-000000000003_0", "title": "1:1 with Jordan", "start": iso(slot + timedelta(hours=4)),
         "end": iso(slot + timedelta(hours=4, minutes=30)), "meeting_no": "456789123", "is_organizer": False,
         "organizer_name": "Jordan Lee", "in_progress": False, "private": True},
    ]


def upcoming(h, req):
    if MODE["calendar_delay"]:
        time.sleep(MODE["calendar_delay"])
    with LOCK:
        cal = MODE["calendar"]
        if cal == "needs_grant" and MODE["granted_at"] and time.time() >= MODE["granted_at"]:
            cal = MODE["calendar"] = "ready"
    if cal == "off":
        return h.send_json({"code": "lark_meeting_join_off", "error": "joining Feishu meetings is off"}, 409) or True
    if cal == "failed":
        return h.send_json({"code": "lark_calendar_failed", "error": "Feishu's calendar did not answer"}, 502) or True
    if cal in ("needs_grant", "unavailable"):
        return h.send_json({"calendar": cal, "events": []}) or True
    return h.send_json({"calendar": "ready", "events": [] if cal == "empty" else events()}) or True


def calendar_grant(h, req):
    if MODE["calendar"] == "off":
        return h.send_json({"code": "lark_meeting_join_off"}, 409) or True
    with LOCK:
        MODE["granted_at"] = time.time() + MODE["grant_after"]
    return h.send_json({"link": "https://accounts.example.com/oauth/v1/device/verify?user_code=ABCD-EFGH"}) or True


def number(raw):
    """The 9 digits the hub reads from meeting_no, or None."""
    link = re.search(r"/j/(\d{9})(?!\d)", raw)
    if link:
        return link.group(1)
    if not re.fullmatch(r"[\d\s-]+", raw):
        return None
    digits = re.sub(r"\D", "", raw)
    return digits if len(digits) == 9 else None


def make_recording(title):
    """The bot's meeting recording, uploaded through the mock's own route (so it lists as recording now and opens), which
    takes only the owner's devices: uploaded as a computer's, then marked as the bot's, as the hub writes it itself."""
    rid = str(uuid.uuid4())
    now = datetime.now(timezone.utc)
    body = {"revision": int(time.time() * 1000), "started_at": iso(now - timedelta(seconds=40)), "device": "computer", "kind": "meeting",
            "title": title, "language": "en", "complete": False,
            "segments": [{"start": 2, "end": 7, "text": "Thanks everyone for joining, let's start with the release plan."},
                         {"start": 9, "end": 15, "text": "The beta goes out on Thursday if the last two fixes land today."}]}
    request = Request("http://127.0.0.1:%d/api/v1/recordings/%s" % (HUB.PORT, rid), data=json.dumps(body).encode(), method="PUT",
                      headers={"Content-Type": "application/json", "Authorization": "Bearer mock"})
    with urlopen(request, timeout=10):
        pass
    with HUB.RECORDINGS_LOCK:
        HUB.RECORDINGS[rid]["device"] = "lark"
        detail = HUB.KB_DETAIL.get(("recordings", rid))
        if detail:
            detail["meta"]["device"] = "lark"
    with LOCK:
        MADE.append(rid)
    return rid


def join(h, req):
    try:
        body = req.json()
    except ValueError:
        body = None
    if not isinstance(body, dict) or not isinstance(body.get("meeting_no"), str):
        return h.send_json({"code": "bad_request", "error": "meeting_no is required"}, 400) or True
    with LOCK:
        ASKED.append({k: body[k] for k in ("meeting_no", "password", "event_id") if k in body})
        mode, reason, delay = MODE["join"], MODE["reason"], MODE["delay"]
    if delay:
        time.sleep(delay)
    if mode == "off":
        return h.send_json({"code": "lark_meeting_join_off", "error": "joining Feishu meetings is off"}, 409) or True
    digits = number(body["meeting_no"])
    if mode == "invalid" or digits is None:
        return h.send_json({"code": "invalid_meeting_no", "error": "not a meeting number"}, 400) or True
    event = next((e for e in events() if e["event_id"] == body.get("event_id")), None)
    title = event["title"] if event else "Meeting %s %s %s" % (digits[:3], digits[3:6], digits[6:])
    if mode == "password":
        given = (body.get("password") or "").strip()
        if given != PASSWORD:
            why = "password_wrong" if given else "password_required"
            return h.send_json({"state": "failed", "reason": why, "message": words(h, why)}) or True
        mode = "joined"
    if mode == "failed":
        return h.send_json({"state": "failed", "reason": reason, "message": words(h, reason)}) or True
    if mode == "waiting":
        rid = str(uuid.uuid4())
        give_up = event["end"] if event else iso(datetime.now(timezone.utc) + timedelta(hours=2))
        with LOCK:
            WAITS[rid] = {"state": "waiting", "title": title, "give_up_at": give_up, "started": False}
        return h.send_json({"recording_id": rid, "state": "waiting", "reason": "not_started", "message": words(h, "not_started"),
                            "give_up_at": give_up}) or True
    return h.send_json({"recording_id": make_recording(title), "state": "joined"}) or True


def read_join(h, req):
    rid = req.match["id"].lower()
    with LOCK:
        wait = WAITS.get(rid)
        if wait and wait["state"] == "waiting" and wait["started"]:
            wait["state"] = "joined"
            wait["recording"] = True
    if not wait:
        return h.send_json({"code": "not_found", "error": "no such join"}, 404) or True
    if wait["state"] == "joined":
        if wait.pop("recording", False):
            wait["id"] = make_recording(wait["title"])
        return h.send_json({"recording_id": wait.get("id", rid), "state": "joined"}) or True
    if wait["state"] == "cancelled":
        return h.send_json({"recording_id": rid, "state": "cancelled"}) or True
    return h.send_json({"recording_id": rid, "state": "waiting", "reason": "not_started", "message": words(h, "not_started"),
                        "give_up_at": wait["give_up_at"]}) or True


def stop(h, req):
    rid = req.match["id"].lower()
    with LOCK:
        wait = WAITS.get(rid)
        if not wait or wait["state"] != "waiting":
            return False  # a recording: recording_stop_mock.py's
        wait["state"] = "cancelled"
    return h.send_json({"state": "ended"}) or True


def configure(h, req):
    if MODE["permissions"] == "apply":
        return h.send_json({"ok": False, "configured": False, "published": False, "issue": "patch_scope",
                            "apply_url": "https://open.example.com/app/permissions/apply?scopes=vc"}) or True
    return h.send_json({"ok": True, "configured": True, "published": True, "version_id": "mock-1"}) or True


def control(h, req):
    q = {k: v[-1] for k, v in req.query.items()}
    problems = []
    with LOCK:
        for key, allowed in (("calendar", CALENDARS), ("join", JOINS), ("reason", REASONS), ("permissions", ("ok", "apply"))):
            if key in q:
                if q[key] in allowed:
                    MODE[key] = q[key]
                else:
                    problems.append("%s must be one of %s" % (key, ", ".join(allowed)))
        for key in ("delay", "calendar_delay", "grant_after"):
            if key in q:
                try:
                    MODE[key] = max(0.0, min(30.0, float(q[key])))
                except ValueError:
                    problems.append("%s must be a number of seconds" % key)
        if "calendar" in q:
            MODE["granted_at"] = 0.0
        if "feature" in q:
            MODE["feature"] = q["feature"] != "0"
        if q.get("start") == "1":
            for wait in WAITS.values():
                wait["started"] = True
        out = {"mode": {k: v for k, v in MODE.items() if k != "granted_at"}, "asked": list(ASKED),
               "waits": {k: v["state"] for k, v in WAITS.items()}}
    if problems:
        return h.send_json({"error": "; ".join(problems), **out}, 400) or True
    return h.send_json(out) or True


def forget_recordings():
    """The bot's recordings go again, so the next moment starts from the fixtures alone."""
    with LOCK:
        made, MADE[:] = list(MADE), []
    with HUB.RECORDINGS_LOCK:
        for rid in made:
            HUB.RECORDINGS.pop(rid, None)
            HUB.RECORDING_UPLOADED.pop(rid, None)
            HUB.TRANSCRIPTIONS.pop(rid, None)
            HUB.KB_DETAIL.pop(("recordings", rid), None)
        HUB.KB["recordings"] = [e for e in HUB.KB.get("recordings", []) if e.get("id") not in made]


def reset():
    with LOCK:
        MODE.clear()
        MODE.update(defaults())
        ASKED.clear()
        WAITS.clear()
    forget_recordings()


def register(d):
    global HUB
    HUB = d.hub
    d.help(HELP)
    if not ENV:
        return  # a hub from before: no feature, no routes
    d.feature("lark_meeting_join", when=lambda: MODE["feature"])
    d.route("GET", "/api/v1/meetings/lark/upcoming", upcoming)
    d.route("POST", "/api/v1/meetings/lark/calendar-grant", calendar_grant)
    d.route("POST", "/api/v1/meetings/lark/join", join)
    d.route("GET", r"/api/v1/meetings/lark/join/(?P<id>[^/]+)", read_join)
    d.route("POST", r"/api/v1/recordings/(?P<id>[^/]+)/stop", stop)
    d.route("POST", "/api/v1/bots/feishu/meetings/configure", configure)
    d.route("GET", "/mock/lark-meeting-join", control)
    d.on_reset(reset)
