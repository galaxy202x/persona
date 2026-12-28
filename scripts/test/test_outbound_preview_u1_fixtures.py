"""spec/fixtures/outbound-preview/u1: U1 outbound preview full-content visibility fixtures.

Run: python3 -B scripts/test/test_outbound_preview_u1_fixtures.py -v

Validates cases.json against schema.json with the repository's standard-library schema validator, then replays every
event sequence through a small independent reference model of the cross-client contract documented in
spec/fixtures/outbound-preview/u1/README.md and enforced by the U1-V1 through U1-V7 clauses of
docs/review/ux-invariants.md: full-body visibility before irreversible approval, no quick allow on outward or
unseen folded/truncated/absent bodies, one canonical message_preview source, displayed/submitted/applied edit and
revision equality, complete truncation metadata and gates, target/sender/mentions/attachments/reply visibility,
and additive backward compatibility. Every one of the 32 required scenarios must be present.

All 32 scenarios are deterministic and every source reference is a repository file:line verified to exist.
"""
import copy
import hashlib
import importlib.util
import json
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DIR = ROOT / "spec" / "fixtures" / "outbound-preview" / "u1"
SCHEMA_PATH = DIR / "schema.json"
CASES_PATH = DIR / "cases.json"
README_PATH = DIR / "README.md"

REQUIRED_CASES = (
    "message_send_short_full_preview_web",
    "message_send_long_folded_expand_before_allow",
    "message_send_editable_edited_revision_matches",
    "message_send_outward_requires_review_quick_denied",
    "larkx_send_full_summary_card_most_boundary",
    "larkx_send_over_card_most_truncated_notice",
    "larkx_edit_original_120_truncated_marked",
    "larkx_edit_reply_quoted_200_truncated_marked",
    "larkx_send_dm_target_and_sender_visible",
    "mail_send_body_and_attachments_preview_required",
    "mcp_outward_500_summary_cap_blocks_quick_allow",
    "mcp_outward_editable_full_preview",
    "collab_send_body_only_in_preview_all_clients",
    "larkcli_single_static_call_preview_full",
    "larkcli_multi_call_no_preview_requires_review",
    "larkcli_inline_preview_off_requires_review",
    "feishu_bot_2500_summary_cap_blocks_allow",
    "feishu_bot_editable_1000_degrade_note",
    "android_blocks_quick_allow_outward_editable_preview",
    "apple_requires_interactive_outward_missing_field",
    "tray_inbox_draft_requires_full_confirm",
    "inbox_draft_card_expand_or_confirm_before_send",
    "harmony_suggestion_five_line_fold_requires_full",
    "truncated_preview_blocks_no_card_and_autonomous_send",
    "blank_editable_text_absent_refuses_preview",
    "whitespace_editable_text_degrade_forces_review",
    "outward_channel_without_outward_flag_degrade_review_floor",
    "edited_stale_and_missing_approved_digest_refused",
    "everyone_mention_cjk_labels_block_no_card_and_autonomous",
    "everyone_mention_ellipsis_label_blocks_no_card_and_autonomous",
    "everyone_mention_body_tag_blocks_no_card_and_autonomous",
    "crlf_bare_cr_draft_lf_normalized_digest_approves",
)

CHANNELS = (
    "message_send",
    "larkx_send",
    "larkx_send_dm",
    "larkx_edit",
    "mail_send",
    "collab_send",
    "mcp_outward",
    "larkcli",
)
SURFACES = (
    "notification",
    "lockscreen",
    "watch",
    "siri",
    "tray",
    "inbox_draft",
    "inbox_suggestion",
    "feed_message",
    "agents_list",
    "glass_needs_you",
    "overview",
    "spacepro",
    "xiaoyi_inline",
    "feishu_card",
)
CLIENTS = ("server", "web", "apple", "android", "harmony", "legacy")
KNOWN_DIFF_CLIENTS = ("server", "web", "apple", "android", "harmony")
ENTRIES = ("card", "quick", "direct", "open")
PREVIEW_STATES = ("absent", "full", "truncated")
TRUNCATION_REASONS = ("transport_cap", "preview_cap", "summary_cap", "card_cap")
CONTRACT_CLAUSES = ("U1-V1", "U1-V2", "U1-V3", "U1-V4", "U1-V5", "U1-V6", "U1-V7")
EVENT_TYPES = (
    "view",
    "expand",
    "confirm_full_body",
    "edit",
    "submit",
    "quick_allow",
    "direct_send",
    "approve",
    "deny",
    "no_card_send",
    "autonomous_approve",
    "truncate_preview",
    "degrade_preview",
)
SOURCE_RE = re.compile(r"^([A-Za-z0-9_./-]+):([0-9]+)$")
SENDER_IDENTITIES = ("bot", "user")

SUMMARY_KEYS = (
    "shown_full_body",
    "expanded",
    "confirmed_full_body",
    "decision",
    "decision_entry",
    "send_mode",
    "decisions_recorded",
    "displayed_text",
    "submitted_text",
    "applied_body",
    "applied_text_source",
    "hash_bound",
    "revision",
    "submitted_revision",
    "applied_revision",
    "preview_state",
    "preview_source",
    "requires_review",
    "truncation",
    "truncation_notice",
    "target_visible",
    "sender_visible",
    "mentions_visible",
    "attachments_visible",
    "reply_visible",
    "quick_allow_offered",
    "direct_send_offered",
    "no_card_send_allowed",
    "autonomous_allowed",
    "refusals",
)


def load_module(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / "test" / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


ext = load_module("test_extension_schema")


class ReplayError(ValueError):
    pass


def sha256_text(text):
    normalized = text.replace("\r\n", "\n").replace("\r", "\n")
    return hashlib.sha256(normalized.encode("utf-8")).hexdigest()


def mentions_everyone(labels, body=""):
    if len(labels) >= 20:
        return True
    if isinstance(body, str) and re.search(r"(?i)<at\b[^>]*\ball\b", body):
        return True
    for label in labels:
        lowered = label.strip().lower().lstrip("@")
        if lowered in (
            "all",
            "everyone",
            "\u6240\u6709\u4eba",
            "\u5168\u4f53\u6210\u5458",
            # U+5168 U+54E1 (traditional CJK all-members label matching sender_guard.go:247 and larkgate_card_context.go:993)
            "\u5168\u54e1",
        ):
            return True
        if (
            lowered.endswith("(all)")
            or lowered.endswith("\u2026")
            or lowered.endswith("...")
        ):
            return True
    return False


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
    """Independent reference model of the U1 outbound preview contract."""

    def __init__(self, case):
        initial = case["initial"]
        self.channel = initial["channel"]
        self.surface = initial["surface"]
        self.client = initial["client"]
        self.entry = initial["entry"]
        self.outward_write = initial["outward_write"]
        self.requires_review = initial["requires_review"]
        self.body_runes = initial["body_runes"]
        self.body_lines = initial["body_lines"]
        self.fold_lines = initial["fold_lines"]
        self.preview_state = initial["preview_state"]
        self.truncation = copy.deepcopy(initial["truncation"])
        self.editable_text = initial["editable_text"]
        self.body_text = initial.get("body_text")
        self.summary_text = initial["summary"]
        self.target = copy.deepcopy(initial["target"])
        self.mentions = list(initial["mentions"])
        self.sender_options = copy.deepcopy(initial["sender_options"])
        self.default_sender = initial["default_sender"]
        self.attachments = list(initial["attachments"])
        self.reply_preview = copy.deepcopy(initial["reply_preview"])
        self.outbound_user_confirm = initial["outbound_user_confirm"]
        self.autonomous = initial["autonomous"]
        self.revision = initial["revision"]
        self.shown_full_body = False
        self.expanded = False
        self.confirmed_full_body = False
        self.edited_text = None
        self.submitted_text = None
        self.submitted_revision = None
        self.submitted_draft_sha256 = None
        self.submitted_approved_sha256 = None
        self.decision = "none"
        self.decision_entry = "none"
        self.send_mode = "none"
        self.decisions_recorded = 0
        self.applied_body = None
        self.applied_text_source = "none"
        self.applied_revision = None
        self.hash_bound = None
        self.refusals = []
        self.check_domains()

    def check_domains(self):
        errors = []
        if self.channel not in CHANNELS:
            errors.append(f"unknown channel {self.channel!r}")
        if self.surface not in SURFACES:
            errors.append(f"unknown surface {self.surface!r}")
        if self.client not in CLIENTS:
            errors.append(f"unknown client {self.client!r}")
        if self.entry not in ENTRIES:
            errors.append(f"unknown entry {self.entry!r}")
        if self.preview_state not in PREVIEW_STATES:
            errors.append(f"unknown preview_state {self.preview_state!r}")
        if not isinstance(self.outward_write, bool) or not isinstance(self.requires_review, bool):
            errors.append("outward_write and requires_review must be booleans")
        if self.body_text is not None and not isinstance(self.body_text, str):
            errors.append("body_text must be a string or null")
        if not isinstance(self.autonomous, bool):
            errors.append("autonomous must be a boolean")
        if self.outbound_user_confirm not in ("on", "off"):
            errors.append(f"unknown outbound_user_confirm {self.outbound_user_confirm!r}")
        if not isinstance(self.fold_lines, int) or not isinstance(self.body_lines, int):
            errors.append("body_lines and fold_lines must be integers")
        elif self.fold_lines < 1 or self.body_lines < 0 or self.body_runes < 0:
            errors.append("body and fold counts are out of range")
        if not isinstance(self.revision, str) or not self.revision:
            errors.append("revision must be a non-empty string")
        if self.preview_state == "truncated":
            if not isinstance(self.truncation, dict):
                errors.append("truncated preview requires truncation metadata")
            else:
                if self.truncation.get("reason") not in TRUNCATION_REASONS:
                    errors.append(f"unknown truncation reason {self.truncation.get('reason')!r}")
                if self.truncation.get("original_runes") != self.body_runes:
                    errors.append("truncation.original_runes must equal body_runes")
                if self.body_runes < 1:
                    errors.append("truncated preview requires a non-empty body")
        elif self.truncation is not None:
            errors.append("non-truncated preview must not carry truncation metadata")
        if self.preview_state == "full" and self.truncation is not None:
            errors.append("full preview must not carry truncation metadata")
        if self.entry not in ENTRIES:
            errors.append(f"unknown entry {self.entry!r}")
        for option in self.sender_options:
            if option.get("identity") not in SENDER_IDENTITIES:
                errors.append(f"unknown sender identity {option.get('identity')!r}")
            if not option.get("key") or not option.get("label"):
                errors.append("sender option requires key and label")
        if self.default_sender is not None and not isinstance(self.default_sender, str):
            errors.append("default_sender must be a string or null")
        if errors:
            raise ReplayError("; ".join(errors))

    @property
    def folded(self):
        return self.body_lines > self.fold_lines

    def has_editable_text(self):
        return isinstance(self.editable_text, str) and bool(self.editable_text.strip())

    def is_outward_card(self):
        return self.outward_write or self.preview_state != "absent" or self.has_editable_text() or self.channel in CHANNELS

    def preview_source(self):
        if self.preview_state != "absent" or self.has_editable_text():
            return "canonical"
        return "summary"

    def canonical_text(self):
        if self.has_editable_text():
            return self.editable_text
        if isinstance(self.body_text, str) and self.body_text:
            return self.body_text
        return f"body:{self.channel}:{self.body_runes}"

    def displayed_text(self):
        if self.edited_text is not None:
            return self.edited_text
        return self.canonical_text()

    def body_available(self):
        return self.preview_state != "absent" or self.has_editable_text()

    def has_everyone_mention(self):
        texts = [self.canonical_text(), self.displayed_text()]
        if isinstance(self.body_text, str) and self.body_text:
            texts.append(self.body_text)
        return any(mentions_everyone(self.mentions, text) for text in texts)

    def truncation_notice(self):
        if self.preview_state != "truncated" or not isinstance(self.truncation, dict):
            return False
        reason = self.truncation.get("reason")
        original = self.truncation.get("original_runes")
        return (
            reason in TRUNCATION_REASONS
            and isinstance(original, int)
            and not isinstance(original, bool)
            and original > 0
        )

    def sender_autonomous_ok(self):
        if not self.sender_options:
            return True
        if not self.default_sender:
            return False
        matches = [o for o in self.sender_options if o.get("key") == self.default_sender]
        if len(matches) != 1:
            return False
        option = matches[0]
        if option.get("disabled") is True:
            return False
        return option.get("identity") == "bot"

    def quick_block_reasons(self):
        reasons = []
        if self.preview_state == "absent":
            reasons.append("preview_absent")
        elif self.preview_state == "truncated":
            reasons.append("preview_truncated")
        if self.preview_source() == "summary":
            reasons.append("summary_only")
        if self.folded and not self.shown_full_body:
            reasons.append("body_folded")
        if self.requires_review:
            reasons.append("requires_review")
        if self.sender_options:
            reasons.append("sender_options")
        if self.is_outward_card():
            reasons.append("outward")
        return reasons

    def direct_block_reasons(self):
        reasons = self.direct_body_reasons()
        if self.sender_options:
            reasons.append("sender_options")
        if not (self.shown_full_body or self.confirmed_full_body):
            reasons.append("full_body_unseen")
        return reasons

    def direct_body_reasons(self):
        reasons = []
        if self.preview_state == "absent":
            reasons.append("preview_absent")
        elif self.preview_state == "truncated":
            reasons.append("preview_truncated")
        if self.preview_source() != "canonical":
            reasons.append("summary_only")
        return reasons

    def no_card_block_reasons(self):
        reasons = []
        if self.outbound_user_confirm != "off":
            reasons.append("user_confirm_on")
        reasons.extend(self.direct_body_reasons())
        if not self.shown_full_body:
            reasons.append("full_body_unseen")
        if not self.sender_autonomous_ok():
            reasons.append("sender_autonomous_blocked")
        if self.has_everyone_mention():
            reasons.append("mentions_everyone")
        return reasons

    def autonomous_block_reasons(self):
        reasons = []
        if not self.autonomous:
            reasons.append("not_autonomous")
        reasons.extend(self.direct_body_reasons())
        if not self.shown_full_body:
            reasons.append("full_body_unseen")
        if not self.sender_autonomous_ok():
            reasons.append("sender_autonomous_blocked")
        if self.has_everyone_mention():
            reasons.append("mentions_everyone")
        return reasons

    def submission_block_reasons(self):
        reasons = []
        if self.submitted_revision is None:
            reasons.append("revision_missing")
        elif self.submitted_revision == "unknown":
            reasons.append("revision_unknown")
        elif self.submitted_revision != self.revision:
            reasons.append("revision_stale")
        if self.submitted_text is None:
            reasons.append("text_missing")
        elif self.submitted_text != self.displayed_text():
            reasons.append("text_mismatch")
        if self.submitted_draft_sha256 is None:
            reasons.append("draft_hash_missing")
        elif self.submitted_draft_sha256 != sha256_text(self.canonical_text()):
            reasons.append("draft_hash_mismatch")
        if self.submitted_approved_sha256 is None:
            reasons.append("approved_hash_missing")
        elif self.submitted_approved_sha256 != sha256_text(self.displayed_text()):
            reasons.append("approved_hash_mismatch")
        return reasons

    def refuse(self, action, reason):
        self.refusals.append({"action": action, "reason": reason})

    def _commit_approve(self, action, entry, mode):
        self.decision = "approve"
        self.decision_entry = entry
        self.send_mode = mode
        self.decisions_recorded = 1
        self.applied_body = self.displayed_text()
        self.applied_text_source = "edited" if self.edited_text is not None else "original"
        self.applied_revision = self.submitted_revision
        displayed_sha = sha256_text(self.displayed_text())
        applied_sha = sha256_text(self.applied_body)
        submitted_sha = (
            sha256_text(self.submitted_text) if self.submitted_text is not None else None
        )
        self.hash_bound = (
            self.submitted_draft_sha256 is not None
            and self.submitted_approved_sha256 is not None
            and self.submitted_draft_sha256 == sha256_text(self.canonical_text())
            and self.submitted_approved_sha256 == displayed_sha
            and submitted_sha == displayed_sha
            and applied_sha == displayed_sha
        )

    def _decide(self, action, entry=None, mode="card"):
        if self.decision != "none" or self.decisions_recorded != 0:
            return self.refuse(action, "already_decided")
        if action == "approve":
            if self.entry not in ("card", "open"):
                return self.refuse(action, "wrong_entry")
            if not self.shown_full_body:
                return self.refuse(action, "full_body_unseen")
            reasons = self.submission_block_reasons()
        elif action == "quick_allow":
            blocked = self.quick_block_reasons()
            if blocked:
                return self.refuse(action, blocked[0])
            if self.entry != "quick":
                return self.refuse(action, "wrong_entry")
            reasons = self.submission_block_reasons()
        elif action == "direct_send":
            if self.entry != "direct":
                return self.refuse(action, "wrong_entry")
            blocked = self.direct_block_reasons()
            if blocked:
                return self.refuse(action, blocked[0])
            reasons = self.submission_block_reasons()
        elif action == "no_card_send":
            blocked = self.no_card_block_reasons()
            if blocked:
                return self.refuse(action, blocked[0])
            reasons = self.submission_block_reasons()
        elif action == "autonomous_approve":
            blocked = self.autonomous_block_reasons()
            if blocked:
                return self.refuse(action, blocked[0])
            reasons = self.submission_block_reasons()
        else:
            raise ReplayError(f"unknown decision action {action!r}")
        if reasons:
            return self.refuse(action, reasons[0])
        self._commit_approve(action, entry if entry is not None else self.entry, mode)

    def apply(self, event):
        kind = event.get("type")
        if kind not in EVENT_TYPES:
            raise ReplayError(f"unknown event type {kind!r}")
        if kind == "view":
            if self.preview_state == "absent" and not self.has_editable_text():
                return self.refuse(kind, "preview_absent")
            self.shown_full_body = True
        elif kind == "expand":
            if self.expanded:
                return self.refuse(kind, "already_expanded")
            if self.preview_state == "absent" and not self.has_editable_text():
                return self.refuse(kind, "preview_absent")
            self.expanded = True
            self.shown_full_body = True
        elif kind == "confirm_full_body":
            if self.preview_state == "absent":
                return self.refuse(kind, "preview_absent")
            if self.preview_state == "truncated":
                return self.refuse(kind, "preview_truncated")
            if self.preview_source() != "canonical":
                return self.refuse(kind, "summary_only")
            self.confirmed_full_body = True
        elif kind == "edit":
            if self.decision != "none":
                return self.refuse(kind, "already_decided")
            if not self.has_editable_text():
                return self.refuse(kind, "not_editable")
            text = event.get("text")
            if not isinstance(text, str) or not text.strip():
                return self.refuse(kind, "empty_text")
            self.edited_text = text
            self.submitted_revision = None
            self.submitted_text = None
            self.submitted_draft_sha256 = None
            self.submitted_approved_sha256 = None
        elif kind == "submit":
            if self.decision != "none":
                return self.refuse(kind, "already_decided")
            revision = event.get("revision")
            if revision == "":
                revision = None
            self.submitted_revision = revision
            edited = event.get("edited_text")
            self.submitted_text = edited if edited is not None else self.displayed_text()
            draft_sha = event.get("draft_sha256")
            approved_sha = event.get("approved_text_sha256")
            self.submitted_draft_sha256 = (
                draft_sha if isinstance(draft_sha, str) and draft_sha else None
            )
            self.submitted_approved_sha256 = (
                approved_sha if isinstance(approved_sha, str) and approved_sha else None
            )
        elif kind == "approve":
            self._decide("approve")
        elif kind == "quick_allow":
            self._decide("quick_allow", entry="quick", mode="card")
        elif kind == "direct_send":
            self._decide("direct_send", entry="direct", mode="card")
        elif kind == "no_card_send":
            self._decide("no_card_send", entry="direct", mode="no_card")
        elif kind == "autonomous_approve":
            self._decide("autonomous_approve", entry="open", mode="autonomous")
        elif kind == "deny":
            if self.decision != "none" or self.decisions_recorded != 0:
                return self.refuse(kind, "already_decided")
            self.decision = "deny"
            self.decision_entry = self.entry
            self.send_mode = "card"
            self.decisions_recorded = 1
            self.applied_body = None
            self.applied_text_source = "none"
            self.applied_revision = None
            self.hash_bound = None
        elif kind == "truncate_preview":
            reason = event.get("reason")
            if reason not in TRUNCATION_REASONS:
                return self.refuse(kind, "invalid_reason")
            if self.body_runes < 1:
                return self.refuse(kind, "empty_body")
            self.preview_state = "truncated"
            self.truncation = {"reason": reason, "original_runes": self.body_runes}
            self.shown_full_body = False
            self.expanded = False
            self.confirmed_full_body = False
        elif kind == "degrade_preview":
            self.preview_state = "absent"
            self.truncation = None
            self.shown_full_body = False
            self.expanded = False
            self.confirmed_full_body = False
            if self.is_outward_card() and not self.has_editable_text():
                self.requires_review = True
        self.check_domains()

    def summary(self):
        decided = self.decision != "none" or self.decisions_recorded != 0
        displayed = self.displayed_text()
        return {
            "shown_full_body": self.shown_full_body,
            "expanded": self.expanded,
            "confirmed_full_body": self.confirmed_full_body,
            "decision": self.decision,
            "decision_entry": self.decision_entry,
            "send_mode": self.send_mode,
            "decisions_recorded": self.decisions_recorded,
            "displayed_text": displayed,
            "submitted_text": self.submitted_text,
            "applied_body": self.applied_body,
            "applied_text_source": self.applied_text_source,
            "hash_bound": self.hash_bound,
            "revision": self.revision,
            "submitted_revision": self.submitted_revision,
            "applied_revision": self.applied_revision,
            "preview_state": self.preview_state,
            "preview_source": self.preview_source(),
            "requires_review": self.requires_review,
            "truncation": copy.deepcopy(self.truncation),
            "truncation_notice": self.truncation_notice(),
            "target_visible": self.body_available() and self.target is not None,
            "sender_visible": self.body_available()
            and (bool(self.sender_options) or self.default_sender is not None),
            "mentions_visible": self.body_available() and bool(self.mentions),
            "attachments_visible": self.body_available() and bool(self.attachments),
            "reply_visible": self.body_available() and self.reply_preview is not None,
            "quick_allow_offered": (not decided) and not self.quick_block_reasons(),
            "direct_send_offered": (not decided) and not self.direct_block_reasons(),
            "no_card_send_allowed": (not decided) and not self.no_card_block_reasons(),
            "autonomous_allowed": (not decided) and not self.autonomous_block_reasons(),
            "refusals": copy.deepcopy(self.refusals),
        }


def check_invariants(state, summary, where):
    """Check the U1-V1 through U1-V7 clauses over one summary."""
    errors = []
    if set(summary) != set(SUMMARY_KEYS):
        missing = sorted(set(SUMMARY_KEYS) - set(summary))
        extra = sorted(set(summary) - set(SUMMARY_KEYS))
        if missing:
            errors.append(f"{where}: missing summary keys {missing}")
        if extra:
            errors.append(f"{where}: unknown summary keys {extra}")
        if missing:
            return errors
    decision = summary["decision"]
    entry = summary["decision_entry"]
    mode = summary["send_mode"]
    preview = summary["preview_state"]
    shown = summary["shown_full_body"]
    folded_unseen = state.folded and not shown
    # U1-V1: full body must be seen before an irreversible in-card approval of an outward card.
    if (
        decision == "approve"
        and state.is_outward_card()
        and entry in ("card", "open")
        and not shown
    ):
        errors.append(f"{where}: U1-V1 outward card approval without full body seen")
    if shown and summary["preview_source"] != "canonical":
        errors.append(f"{where}: U1-V3 shown body came from summary instead of canonical preview")
    # U1-V2: no quick allow on outward or truncated/folded/absent bodies; no offer while unsafe.
    if decision == "approve" and entry == "quick":
        if (
            state.is_outward_card()
            or preview != "full"
            or summary["requires_review"]
            or state.sender_options
            or folded_unseen
        ):
            errors.append(f"{where}: U1-V2 quick allow taken while outward or body unseen")
    if summary["quick_allow_offered"] and (
        state.is_outward_card()
        or preview != "full"
        or summary["requires_review"]
        or state.sender_options
        or folded_unseen
    ):
        errors.append(f"{where}: U1-V2 quick allow offered while outward or body unseen")
    # U1-V2/I3: direct send requires full-body visibility or explicit full-body confirmation.
    if decision == "approve" and entry == "direct":
        if not (shown or summary["confirmed_full_body"]):
            errors.append(f"{where}: U1-V2 direct send without full body seen or confirmed")
        if preview != "full":
            errors.append(f"{where}: U1-V5 direct send from a non-full preview")
        if state.sender_options:
            errors.append(f"{where}: U1-V6 direct send with sender_options only")
    if summary["direct_send_offered"] and (
        preview != "full"
        or state.sender_options
        or not (shown or summary["confirmed_full_body"])
    ):
        errors.append(f"{where}: U1-V2 direct send offered while body unseen or non-full")
    # U1-V3: missing message_preview without editable_text requires server requires_review.
    if (
        state.is_outward_card()
        and preview == "absent"
        and not state.has_editable_text()
        and not summary["requires_review"]
    ):
        errors.append(f"{where}: U1-V3 outward card missing preview and editable_text without requires_review")
    # U1-V4: edit, displayed text and applied body consistency; hash binding on approval.
    if decision == "approve":
        if summary["displayed_text"] != summary["submitted_text"]:
            errors.append(f"{where}: U1-V4 submitted text differs from displayed text")
        if summary["applied_body"] != summary["displayed_text"]:
            errors.append(f"{where}: U1-V4 applied body differs from displayed text")
        expected_source = "edited" if state.edited_text is not None else "original"
        if summary["applied_text_source"] != expected_source:
            errors.append(f"{where}: U1-V4 applied text source {summary['applied_text_source']!r} != {expected_source!r}")
        if summary["hash_bound"] is not True:
            errors.append(f"{where}: U1-V4 displayed/submitted/applied hash binding failed")
        if (
            state.submitted_draft_sha256 is None
            or state.submitted_draft_sha256 != sha256_text(state.canonical_text())
        ):
            errors.append(f"{where}: U1-V4 draft_sha256 missing or stale on approval")
        if (
            state.submitted_approved_sha256 is None
            or state.submitted_approved_sha256 != sha256_text(state.displayed_text())
        ):
            errors.append(f"{where}: U1-V4 approved_text_sha256 missing or stale on approval")
        if summary["applied_revision"] != summary["revision"]:
            errors.append(f"{where}: U1-V4 applied revision differs from card revision")
        if summary["submitted_revision"] != summary["revision"]:
            errors.append(f"{where}: U1-V4 submitted revision differs from card revision")
    else:
        if summary["applied_body"] is not None:
            errors.append(f"{where}: U1-V4 applied body set without an approval")
        if summary["applied_text_source"] != "none":
            errors.append(f"{where}: U1-V4 applied text source set without an approval")
        if summary["hash_bound"] is not None:
            errors.append(f"{where}: U1-V4 hash binding set without an approval")
    if summary["submitted_text"] is not None:
        if state.edited_text is not None and summary["submitted_text"] != state.edited_text:
            errors.append(f"{where}: U1-V4 submitted text differs from edited text")
    # U1-V5: explicit truncation metadata and gates.
    if preview == "truncated":
        truncation = summary["truncation"]
        if (
            not isinstance(truncation, dict)
            or truncation.get("reason") not in TRUNCATION_REASONS
            or not isinstance(truncation.get("original_runes"), int)
            or isinstance(truncation.get("original_runes"), bool)
            or truncation.get("original_runes", 0) < 1
        ):
            errors.append(f"{where}: U1-V5 truncated preview lacks complete truncation metadata")
        if not summary["truncation_notice"]:
            errors.append(f"{where}: U1-V5 truncated preview lacks a truncation notice")
        if decision == "approve" and not (mode == "card" and entry in ("card", "open")):
            errors.append(f"{where}: U1-V5 truncated preview allowed {mode}/{entry} approval")
        if summary["quick_allow_offered"]:
            errors.append(f"{where}: U1-V5 truncated preview offers quick allow")
        if summary["direct_send_offered"]:
            errors.append(f"{where}: U1-V5 truncated preview offers direct send")
        if summary["no_card_send_allowed"]:
            errors.append(f"{where}: U1-V5 truncated preview allows no-card send")
        if summary["autonomous_allowed"]:
            errors.append(f"{where}: U1-V5 truncated preview allows autonomous approval")
    elif summary["truncation"] is not None:
        errors.append(f"{where}: U1-V5 non-truncated preview carries truncation metadata")
    if summary["truncation_notice"] and preview != "truncated":
        errors.append(f"{where}: U1-V5 truncation notice shown on a non-truncated preview")
    # U1-V5: no-card send and autonomous approval require a full canonical body seen.
    if decision == "approve" and mode == "no_card":
        if preview != "full" or not shown:
            errors.append(f"{where}: U1-V5 no-card send without full body seen")
    if decision == "approve" and mode == "autonomous":
        if preview != "full" or not shown:
            errors.append(f"{where}: U1-V5 autonomous approval without full body seen")
    if summary["no_card_send_allowed"] and (
        preview != "full" or not shown or state.outbound_user_confirm != "off"
    ):
        errors.append(f"{where}: U1-V5 no-card send allowed while unsafe")
    if summary["autonomous_allowed"] and (preview != "full" or not shown or not state.autonomous):
        errors.append(f"{where}: U1-V5 autonomous approval allowed while unsafe")
    # U1-V6: target, sender, mentions, attachments and reply visibility; sender_options quick-gate.
    body_visible = preview != "absent" or state.has_editable_text()
    expected_visible = {
        "target_visible": body_visible and state.target is not None,
        "sender_visible": body_visible
        and (bool(state.sender_options) or state.default_sender is not None),
        "mentions_visible": body_visible and bool(state.mentions),
        "attachments_visible": body_visible and bool(state.attachments),
        "reply_visible": body_visible and state.reply_preview is not None,
    }
    if decision == "approve" or shown:
        for key, expected in expected_visible.items():
            if summary[key] != expected:
                errors.append(f"{where}: U1-V6 {key}={summary[key]!r} expected {expected!r}")
    if state.sender_options and summary["quick_allow_offered"]:
        errors.append(f"{where}: U1-V6 sender_options offered silent quick allow")
    # U1-V7: legacy clients ignore additive fields while requires_review enforces the floor.
    if state.client == "legacy" and summary["requires_review"] and decision == "approve":
        if entry == "quick" or mode in ("no_card", "autonomous"):
            errors.append(f"{where}: U1-V7 legacy client bypassed requires_review floor")
    # U1-V7 / I7: one decision recorded once, never replayed.
    if summary["decisions_recorded"] > 1:
        errors.append(f"{where}: U1-V7 decisions recorded {summary['decisions_recorded']} > 1")
    if (decision != "none") != (summary["decisions_recorded"] == 1):
        errors.append(
            f"{where}: U1-V7 decision {decision!r} and recorded count "
            f"{summary['decisions_recorded']} disagree"
        )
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


def validate_known_differences(case, errors):
    marks = case.get("known_differences", [])
    expected = case["expected"]
    for index, mark in enumerate(marks):
        where = f"{case['name']} known_differences[{index}]"
        client = mark.get("client")
        if client not in KNOWN_DIFF_CLIENTS:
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
    sources = case.get("source", [])
    if not sources:
        errors.append(f"{name}: source must be a non-empty list")
    for ref in sources:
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
    checkpoint_names = set()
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
            checkpoint_names.add(checkpoint)
    final = state.summary()
    errors.extend(check_invariants(state, final, f"{name} final"))
    expected = case["expected"]
    for key in SUMMARY_KEYS:
        if key not in expected:
            errors.append(f"{name}: expected missing {key}")
        elif expected[key] != final[key]:
            errors.append(f"{name}: expected.{key} {expected[key]!r} != replayed {final[key]!r}")
    # The expected summary itself must satisfy the contract invariants (catches tampered expectations).
    errors.extend(check_invariants(state, expected, f"{name} expected"))
    expected_checkpoints = expected.get("checkpoints", {})
    if set(expected_checkpoints) != checkpoint_names:
        errors.append(
            f"{name}: expected checkpoints {sorted(expected_checkpoints)} != event checkpoints "
            f"{sorted(checkpoint_names)}"
        )
    for checkpoint, expectation in expected_checkpoints.items():
        if checkpoint not in checkpoints:
            continue
        observed = checkpoints[checkpoint]
        for key, value in expectation.items():
            if key not in observed:
                errors.append(f"{name} checkpoint {checkpoint}: unknown field {key!r}")
            elif observed[key] != value:
                errors.append(
                    f"{name} checkpoint {checkpoint}: {key} {value!r} != {observed[key]!r}"
                )


def validate_document(document, schema_validator, schema, schema_name="schema.json"):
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
    return errors


class OutboundPreviewU1FixtureTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schema = json.loads(SCHEMA_PATH.read_text(encoding="utf-8"))
        cls.document = json.loads(CASES_PATH.read_text(encoding="utf-8"))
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

    def test_document_matches_schema(self):
        errors = self.validator.errors(self.schema, self.document, SCHEMA_PATH.name)
        self.assertEqual(errors, [])

    def test_all_required_scenarios_present_once(self):
        self.assertEqual(len(REQUIRED_CASES), 32)
        names = [case["name"] for case in self.document["cases"]]
        self.assertEqual(len(names), len(REQUIRED_CASES))
        self.assertEqual(sorted(names), sorted(REQUIRED_CASES))
        self.assertEqual(len(set(names)), len(names))

    def test_every_case_replays_to_expected_contract(self):
        errors = validate_document(self.document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertEqual(errors, [])

    def test_contract_clauses_are_covered(self):
        clauses = set()
        for case in self.document["cases"]:
            clauses.update(case["contract"])
        self.assertEqual(clauses, set(CONTRACT_CLAUSES))

    def test_all_sources_exist_and_lines_are_in_range(self):
        checked = 0
        for case in self.document["cases"]:
            self.assertTrue(case["source"], case["name"])
            for ref in case["source"]:
                self.assertIsNone(check_source_ref(ref), ref)
                checked += 1
            for mark in case.get("known_differences", []):
                for ref in mark["source"]:
                    self.assertIsNone(check_source_ref(ref), ref)
                    checked += 1
        self.assertGreaterEqual(checked, 80)

    def test_known_differences_are_documented_and_non_vacuous(self):
        marks = 0
        clients = set()
        for case in self.document["cases"]:
            for mark in case.get("known_differences", []):
                marks += 1
                clients.add(mark["client"])
                self.assertTrue(mark["replace"], f"{case['name']} {mark['decision']}")
        self.assertGreaterEqual(marks, 24)
        self.assertEqual(clients, set(KNOWN_DIFF_CLIENTS))

    def test_tamper_broken_expectation_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "message_send_short_full_preview_web")
        case["expected"]["applied_body"] = "tampered"
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V4" in error for error in errors), errors)

    def test_tamper_missing_truncation_metadata_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "larkx_send_over_card_most_truncated_notice")
        case["expected"]["truncation"] = None
        case["expected"]["truncation_notice"] = False
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V5" in error for error in errors), errors)

    def test_tamper_truncated_quick_allow_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "mcp_outward_500_summary_cap_blocks_quick_allow")
        case["events"][0] = {"type": "quick_allow"}
        case["events"][0]["checkpoint"] = "after_quick"
        case["expected"]["decision"] = "approve"
        case["expected"]["decision_entry"] = "quick"
        case["expected"]["decisions_recorded"] = 1
        case["expected"]["refusals"] = []
        case["expected"]["checkpoints"] = {
            "after_quick": {
                "decision": "approve",
                "decision_entry": "quick",
                "decisions_recorded": 1,
                "refusals": [],
            }
        }
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V2" in error for error in errors), errors)
        self.assertTrue(any("U1-V5" in error for error in errors), errors)

    def test_tamper_unseen_quick_allow_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "message_send_outward_requires_review_quick_denied")
        case["events"][0] = {"type": "quick_allow"}
        case["events"][0]["checkpoint"] = "after_quick"
        case["expected"]["decision"] = "approve"
        case["expected"]["decision_entry"] = "quick"
        case["expected"]["decisions_recorded"] = 1
        case["expected"]["applied_body"] = case["expected"]["displayed_text"]
        case["expected"]["applied_text_source"] = "original"
        case["expected"]["hash_bound"] = True
        case["expected"]["submitted_text"] = case["expected"]["displayed_text"]
        case["expected"]["submitted_revision"] = "r1"
        case["expected"]["applied_revision"] = "r1"
        case["expected"]["refusals"] = []
        case["expected"]["checkpoints"] = {
            "after_quick": {
                "decision": "approve",
                "decision_entry": "quick",
                "decisions_recorded": 1,
                "refusals": [],
            }
        }
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V2" in error for error in errors), errors)

    def test_tamper_stale_revision_approval_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "message_send_short_full_preview_web")
        case["events"] = [
            {"type": "view"},
            {"type": "submit", "revision": "r0"},
            {"type": "approve"},
        ]
        case["expected"]["decision"] = "approve"
        case["expected"]["decision_entry"] = "card"
        case["expected"]["send_mode"] = "card"
        case["expected"]["decisions_recorded"] = 1
        case["expected"]["submitted_revision"] = "r0"
        case["expected"]["applied_revision"] = "r0"
        case["expected"]["submitted_text"] = case["expected"]["displayed_text"]
        case["expected"]["applied_body"] = case["expected"]["displayed_text"]
        case["expected"]["applied_text_source"] = "original"
        case["expected"]["hash_bound"] = True
        case["expected"]["refusals"] = []
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V4" in error for error in errors), errors)

    def test_tamper_missing_requires_review_floor_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "larkcli_multi_call_no_preview_requires_review")
        case["initial"]["requires_review"] = False
        case["expected"]["requires_review"] = False
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V3" in error for error in errors), errors)

    def test_tamper_vacuous_known_difference_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "message_send_short_full_preview_web")
        mark = case["known_differences"][0]
        mark["replace"] = {"target_visible": case["expected"]["target_visible"]}
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("changes nothing" in error for error in errors), errors)

    def test_tamper_source_out_of_range_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "message_send_short_full_preview_web")
        case["source"][0] = "web/src/views/chat/PermissionCard.tsx:999999"
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("outside" in error for error in errors), errors)

    def test_tamper_double_decision_is_rejected(self):
        document = self.tampered()
        case = self.case(document, "message_send_short_full_preview_web")
        case["events"].append({"type": "approve"})
        case["expected"]["decisions_recorded"] = 2
        case["expected"]["refusals"] = [{"action": "approve", "reason": "already_decided"}]
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V7" in error for error in errors), errors)

    def test_missing_preview_view_is_denied_even_with_requires_review(self):
        case = copy.deepcopy(self.cases["apple_requires_interactive_outward_missing_field"])
        state = State(case)
        self.assertEqual(state.preview_state, "absent")
        self.assertIsNone(state.editable_text)
        self.assertTrue(state.requires_review)
        state.apply({"type": "view"})
        state.apply({"type": "expand"})
        summary = state.summary()
        self.assertFalse(summary["shown_full_body"])
        self.assertFalse(summary["expanded"])
        self.assertEqual(summary["preview_source"], "summary")
        self.assertTrue(summary["requires_review"])
        self.assertEqual(
            summary["refusals"],
            [
                {"action": "view", "reason": "preview_absent"},
                {"action": "expand", "reason": "preview_absent"},
            ],
        )
        self.assertEqual(check_invariants(state, summary, "missing preview view"), [])

    def test_documented_edit_and_revision_gates(self):
        case = self.cases["message_send_editable_edited_revision_matches"]
        self.assertEqual(case["expected"]["decision"], "approve")
        self.assertEqual(case["expected"]["applied_text_source"], "edited")
        self.assertTrue(case["expected"]["hash_bound"])
        self.assertEqual(
            case["expected"]["displayed_text"],
            case["expected"]["submitted_text"],
        )
        self.assertEqual(
            case["expected"]["displayed_text"],
            case["expected"]["applied_body"],
        )
        truncated = self.cases["truncated_preview_blocks_no_card_and_autonomous_send"]
        self.assertEqual(truncated["expected"]["preview_state"], "truncated")
        self.assertEqual(
            truncated["expected"]["refusals"],
            [
                {"action": "no_card_send", "reason": "preview_truncated"},
                {"action": "autonomous_approve", "reason": "preview_truncated"},
            ],
        )
        self.assertEqual(truncated["expected"]["send_mode"], "card")


    def blank_editable_state(
        self,
        editable_text,
        preview_state="absent",
        requires_review=True,
        outward_write=True,
    ):
        case = copy.deepcopy(self.cases["apple_requires_interactive_outward_missing_field"])
        initial = case["initial"]
        initial["editable_text"] = editable_text
        initial["preview_state"] = preview_state
        initial["requires_review"] = requires_review
        initial["outward_write"] = outward_write
        initial["truncation"] = None
        initial["body_runes"] = 120
        initial["body_lines"] = 1
        initial["fold_lines"] = 6
        initial["mentions"] = []
        initial["sender_options"] = []
        initial["default_sender"] = None
        return State(case)

    def test_blank_editable_text_is_missing_preview(self):
        for blank in ("", "   "):
            with self.subTest(editable_text=repr(blank)):
                state = self.blank_editable_state(blank)
                self.assertFalse(state.has_editable_text())
                self.assertTrue(state.is_outward_card())
                self.assertEqual(state.preview_source(), "summary")
                self.assertFalse(state.body_available())
                state.apply({"type": "view"})
                state.apply({"type": "expand"})
                state.apply({"type": "approve"})
                summary = state.summary()
                self.assertFalse(summary["shown_full_body"])
                self.assertFalse(summary["expanded"])
                self.assertEqual(summary["decision"], "none")
                self.assertEqual(summary["preview_source"], "summary")
                self.assertEqual(
                    summary["refusals"],
                    [
                        {"action": "view", "reason": "preview_absent"},
                        {"action": "expand", "reason": "preview_absent"},
                        {"action": "approve", "reason": "full_body_unseen"},
                    ],
                )
                self.assertEqual(check_invariants(state, summary, "blank editable"), [])

    def test_blank_editable_text_degrade_forces_requires_review(self):
        for blank in ("", "   "):
            with self.subTest(editable_text=repr(blank)):
                state = self.blank_editable_state(
                    blank, preview_state="full", requires_review=False
                )
                self.assertFalse(state.has_editable_text())
                self.assertTrue(state.is_outward_card())
                self.assertEqual(state.preview_source(), "canonical")
                self.assertTrue(state.body_available())
                state.apply({"type": "degrade_preview"})
                summary = state.summary()
                self.assertEqual(summary["preview_state"], "absent")
                self.assertEqual(summary["preview_source"], "summary")
                self.assertFalse(state.body_available())
                self.assertTrue(summary["requires_review"])
                self.assertEqual(check_invariants(state, summary, "blank degrade"), [])

    def test_blank_editable_text_without_review_floor_violates_u1_v3(self):
        for blank in ("", "   "):
            with self.subTest(editable_text=repr(blank)):
                state = self.blank_editable_state(
                    blank, preview_state="absent", requires_review=False
                )
                summary = state.summary()
                self.assertEqual(summary["preview_source"], "summary")
                self.assertFalse(summary["requires_review"])
                errors = check_invariants(state, summary, "blank floor")
                self.assertTrue(any("U1-V3" in error for error in errors), errors)

    def test_outward_channel_without_outward_flag_is_outward_card(self):
        state = self.blank_editable_state(
            None,
            preview_state="absent",
            requires_review=False,
            outward_write=False,
        )
        self.assertFalse(state.outward_write)
        self.assertTrue(state.is_outward_card())
        summary = state.summary()
        errors = check_invariants(state, summary, "outward channel floor")
        self.assertTrue(any("U1-V3" in error for error in errors), errors)
        document = self.tampered()
        tampered_case = self.case(document, "apple_requires_interactive_outward_missing_field")
        tampered_case["initial"]["outward_write"] = False
        tampered_case["initial"]["preview_state"] = "absent"
        tampered_case["initial"]["editable_text"] = None
        tampered_case["initial"]["requires_review"] = False
        tampered_case["expected"]["requires_review"] = False
        self.assertEqual(
            self.validator.errors(self.schema, document, SCHEMA_PATH.name), []
        )
        errors = validate_document(document, self.validator, self.schema, SCHEMA_PATH.name)
        self.assertTrue(any("U1-V3" in error for error in errors), errors)

    def test_outward_channel_without_outward_flag_degrade_forces_review(self):
        state = self.blank_editable_state(
            None,
            preview_state="full",
            requires_review=False,
            outward_write=False,
        )
        self.assertFalse(state.outward_write)
        self.assertTrue(state.is_outward_card())
        self.assertEqual(state.quick_block_reasons(), ["outward"])
        state.apply({"type": "degrade_preview"})
        summary = state.summary()
        self.assertTrue(summary["requires_review"])
        self.assertEqual(summary["preview_source"], "summary")
        self.assertEqual(
            check_invariants(state, summary, "outward channel degrade"), []
        )

    def edited_case_state(self):
        case = copy.deepcopy(self.cases["message_send_editable_edited_revision_matches"])
        return State(case)

    def test_edited_approval_binds_draft_and_approved_digests(self):
        state = self.edited_case_state()
        state.apply({"type": "view"})
        state.apply({"type": "edit", "text": "Draft line one edited"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "edited_text": "Draft line one edited",
                "draft_sha256": sha256_text("Draft line one"),
                "approved_text_sha256": sha256_text("Draft line one edited"),
            }
        )
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "approve")
        self.assertEqual(summary["decision_entry"], "card")
        self.assertEqual(summary["applied_text_source"], "edited")
        self.assertTrue(summary["hash_bound"])
        self.assertEqual(summary["displayed_text"], "Draft line one edited")
        self.assertEqual(summary["submitted_text"], "Draft line one edited")
        self.assertEqual(summary["applied_body"], "Draft line one edited")
        self.assertEqual(summary["refusals"], [])
        self.assertEqual(
            check_invariants(state, summary, "dual digest approve"), []
        )

    def test_original_draft_digest_as_approved_digest_is_rejected(self):
        state = self.edited_case_state()
        state.apply({"type": "view"})
        state.apply({"type": "edit", "text": "Draft line one edited"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "edited_text": "Draft line one edited",
                "draft_sha256": sha256_text("Draft line one"),
                "approved_text_sha256": sha256_text("Draft line one"),
            }
        )
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "none")
        self.assertIsNone(summary["hash_bound"])
        self.assertEqual(
            summary["refusals"],
            [{"action": "approve", "reason": "approved_hash_mismatch"}],
        )
        self.assertEqual(
            check_invariants(state, summary, "stale approved digest"), []
        )

    def test_missing_approved_digest_is_rejected(self):
        state = self.edited_case_state()
        state.apply({"type": "view"})
        state.apply({"type": "edit", "text": "Draft line one edited"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "edited_text": "Draft line one edited",
                "draft_sha256": sha256_text("Draft line one"),
            }
        )
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "none")
        self.assertIsNone(summary["hash_bound"])
        self.assertEqual(
            summary["refusals"],
            [{"action": "approve", "reason": "approved_hash_missing"}],
        )
        self.assertEqual(
            check_invariants(state, summary, "missing approved digest"), []
        )

    def test_missing_draft_digest_is_rejected(self):
        state = self.edited_case_state()
        state.apply({"type": "view"})
        state.apply({"type": "edit", "text": "Draft line one edited"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "edited_text": "Draft line one edited",
                "approved_text_sha256": sha256_text("Draft line one edited"),
            }
        )
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "none")
        self.assertIsNone(summary["hash_bound"])
        self.assertEqual(
            summary["refusals"],
            [{"action": "approve", "reason": "draft_hash_missing"}],
        )
        self.assertEqual(
            check_invariants(state, summary, "missing draft digest"), []
        )

    def test_stale_draft_digest_is_rejected(self):
        state = self.edited_case_state()
        state.apply({"type": "view"})
        state.apply({"type": "edit", "text": "Draft line one edited"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "edited_text": "Draft line one edited",
                "draft_sha256": sha256_text("Draft line one edited"),
                "approved_text_sha256": sha256_text("Draft line one edited"),
            }
        )
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "none")
        self.assertIsNone(summary["hash_bound"])
        self.assertEqual(
            summary["refusals"],
            [{"action": "approve", "reason": "draft_hash_mismatch"}],
        )
        self.assertEqual(
            check_invariants(state, summary, "stale draft digest"), []
        )

    def cardless_state(self, mentions, body_text=None):
        case = copy.deepcopy(self.cases["truncated_preview_blocks_no_card_and_autonomous_send"])
        initial = case["initial"]
        initial["channel"] = "message_send"
        initial["surface"] = "feed_message"
        initial["client"] = "web"
        initial["entry"] = "card"
        initial["outward_write"] = True
        initial["requires_review"] = False
        initial["body_lines"] = 1
        initial["fold_lines"] = 6
        initial["preview_state"] = "full"
        initial["truncation"] = None
        initial["editable_text"] = None
        initial["mentions"] = list(mentions)
        initial["sender_options"] = []
        initial["default_sender"] = None
        initial["outbound_user_confirm"] = "off"
        initial["autonomous"] = True
        initial["revision"] = "r1"
        if body_text is not None:
            initial["body_text"] = body_text
            initial["body_runes"] = len(body_text)
        else:
            initial["body_runes"] = 120
        return State(case)

    def assert_everyone_blocks_cardless(self, mentions, body_text=None):
        state = self.cardless_state(mentions, body_text)
        state.apply({"type": "view"})
        digest = sha256_text(state.displayed_text())
        state.apply(
            {
                "type": "submit",
                "revision": "r1",
                "draft_sha256": digest,
                "approved_text_sha256": digest,
            }
        )
        state.apply({"type": "no_card_send"})
        state.apply({"type": "autonomous_approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "none")
        self.assertIsNone(summary["hash_bound"])
        self.assertEqual(
            summary["refusals"],
            [
                {"action": "no_card_send", "reason": "mentions_everyone"},
                {"action": "autonomous_approve", "reason": "mentions_everyone"},
            ],
        )
        self.assertFalse(summary["no_card_send_allowed"])
        self.assertFalse(summary["autonomous_allowed"])
        self.assertEqual(check_invariants(state, summary, "everyone mention"), [])

    def test_edit_invalidates_prior_submission(self):
        draft = "Draft line one"
        edited = "Draft line one edited"
        state = self.edited_case_state()
        state.apply({"type": "view"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "draft_sha256": sha256_text(draft),
                "approved_text_sha256": sha256_text(draft),
            }
        )
        state.apply({"type": "edit", "text": edited})
        self.assertIsNone(state.submitted_revision)
        self.assertIsNone(state.submitted_text)
        self.assertIsNone(state.submitted_draft_sha256)
        self.assertIsNone(state.submitted_approved_sha256)
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "none")
        self.assertIsNone(summary["hash_bound"])
        self.assertEqual(
            summary["refusals"],
            [{"action": "approve", "reason": "revision_missing"}],
        )
        self.assertEqual(
            check_invariants(state, summary, "edit invalidates submit"), []
        )
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "edited_text": edited,
                "draft_sha256": sha256_text(draft),
                "approved_text_sha256": sha256_text(edited),
            }
        )
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "approve")
        self.assertTrue(summary["hash_bound"])
        self.assertEqual(summary["applied_text_source"], "edited")
        self.assertEqual(
            check_invariants(state, summary, "edit resubmit approve"), []
        )

        state = self.edited_case_state()
        state.apply({"type": "view"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "edited_text": edited,
                "draft_sha256": sha256_text(draft),
                "approved_text_sha256": sha256_text(edited),
            }
        )
        state.apply({"type": "edit", "text": edited})
        self.assertIsNone(state.submitted_revision)
        self.assertIsNone(state.submitted_text)
        self.assertIsNone(state.submitted_draft_sha256)
        self.assertIsNone(state.submitted_approved_sha256)
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "none")
        self.assertIsNone(summary["hash_bound"])
        self.assertEqual(
            summary["refusals"],
            [{"action": "approve", "reason": "revision_missing"}],
        )
        self.assertEqual(
            check_invariants(state, summary, "prefilled edit invalidates submit"),
            [],
        )

    def test_everyone_mention_forms_block_cardless_and_autonomous(self):
        cjk_all = "\u6240\u6709\u4eba"
        cjk_members = "\u5168\u4f53\u6210\u5458"
        cjk_traditional = "\u5168\u54e1"
        self.assertEqual("\u5168\u54e1".encode("utf-8"), b"\xe5\x85\xa8\xe5\x93\xa1")
        self.assertTrue(mentions_everyone(["\u5168\u54e1"], "") is True)
        ellipsis = "\u2026"
        body_tag = "<at user_id=\"all\">Everyone</at>"
        forms = [
            ([cjk_all], None),
            ([cjk_members], None),
            ([cjk_traditional], None),
            (["Alice" + ellipsis], None),
            (["Alice"], body_tag),
            (["User%02d" % index for index in range(20)], None),
        ]
        for label in (cjk_all, cjk_members, cjk_traditional, "Alice" + ellipsis):
            self.assertTrue(mentions_everyone([label], ""))
        self.assertTrue(mentions_everyone(["Alice"], body_tag))
        self.assertTrue(
            mentions_everyone(["User%02d" % index for index in range(20)], "")
        )
        for mentions, body_text in forms:
            with self.subTest(mentions=mentions, body_text=body_text):
                self.assertTrue(mentions_everyone(mentions, body_text or ""))
                self.assert_everyone_blocks_cardless(mentions, body_text)

    def test_crlf_and_bare_cr_drafts_match_lf_digest_and_tamper_refused(self):
        lf_text = "Draft line one\nDraft line two\nDraft line three"
        crlf_text = "Draft line one\r\nDraft line two\r\nDraft line three"
        mixed_text = "Draft line one\r\nDraft line two\rDraft line three"
        expected = hashlib.sha256(lf_text.encode("utf-8")).hexdigest()
        self.assertEqual(sha256_text(lf_text), expected)
        self.assertEqual(sha256_text(crlf_text), expected)
        self.assertEqual(sha256_text(mixed_text), expected)
        case = copy.deepcopy(
            self.cases["crlf_bare_cr_draft_lf_normalized_digest_approves"]
        )
        self.assertEqual(case["initial"]["editable_text"], mixed_text)
        self.assertEqual(case["expected"]["decision"], "approve")
        self.assertTrue(case["expected"]["hash_bound"])
        self.assertEqual(case["expected"]["applied_body"], mixed_text)
        state = State(case)
        state.apply({"type": "view"})
        state.apply(
            {
                "type": "submit",
                "revision": "r2",
                "draft_sha256": expected,
                "approved_text_sha256": sha256_text(crlf_text),
            }
        )
        state.apply({"type": "approve"})
        summary = state.summary()
        self.assertEqual(summary["decision"], "approve")
        self.assertTrue(summary["hash_bound"])
        self.assertEqual(summary["refusals"], [])
        self.assertEqual(check_invariants(state, summary, "crlf draft approve"), [])

        tampered = State(case)
        tampered.apply({"type": "view"})
        tampered.apply(
            {
                "type": "submit",
                "revision": "r2",
                "draft_sha256": expected[:-1] + ("0" if expected[-1] != "0" else "1"),
                "approved_text_sha256": expected,
            }
        )
        tampered.apply({"type": "approve"})
        tampered_summary = tampered.summary()
        self.assertEqual(tampered_summary["decision"], "none")
        self.assertIsNone(tampered_summary["hash_bound"])
        self.assertEqual(
            tampered_summary["refusals"],
            [{"action": "approve", "reason": "draft_hash_mismatch"}],
        )
        self.assertEqual(
            check_invariants(tampered, tampered_summary, "crlf tampered digest"),
            [],
        )


if __name__ == "__main__":
    unittest.main(verbosity=2)
