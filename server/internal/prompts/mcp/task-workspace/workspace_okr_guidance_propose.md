Create or update in place one evidence-backed initial target draft, calibration or next-cycle proposal. The same evidence fingerprint is never proposed twice, ignored proposals are not chased, and snoozed or muted directions suppress proactive suggestions. Calibration may not lower targets, relax budgets or reset baselines unless the user explicitly requested an adjustment.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "kind"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "proposal_id": {"type": "string"},
    "kind": {"type": "string", "enum": ["initial_draft", "calibration", "next_cycle"]},
    "expected_revision": {"type": "integer", "minimum": 0},
    "expected_version": {"type": "integer", "minimum": 0},
    "expected_cycle_revision": {"type": "integer", "minimum": 0},
    "evidence_fingerprint": {"type": "string"},
    "evidence_refs": {"type": "array", "items": {"type": "string"}},
    "evidence_summary": {"type": "string"},
    "source_cycle_id": {"type": "string"},
    "expires_at": {"type": "string", "format": "date-time"},
    "draft_only": {"type": "boolean"},
    "draft": {"type": "object"},
    "cycle": {"type": "object"},
    "metrics": {"type": "array", "items": {"type": "object"}},
    "series": {"type": "array", "items": {"type": "object"}}
  }
}
```
