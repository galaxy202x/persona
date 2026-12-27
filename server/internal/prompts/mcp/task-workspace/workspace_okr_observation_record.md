Record one measured fact and let the server recompute reconciliation and attribution. Repeating the same idempotency_key with identical content returns the earlier success; different content conflicts. Collection authorization is required. Do not send verified_self, verified_external, delta or other attribution claims: pass measurement time, series, value, sample count and artifact references only.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "tenure_id", "cycle_id", "observation"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "cycle_id": {"type": "string"},
    "observation": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "series_id", "value"],
      "properties": {
        "id": {"type": "string"},
        "series_id": {"type": "string"},
        "value": {"type": "number"},
        "measured_at": {"type": "string", "format": "date-time"},
        "env_fingerprint": {"type": "string"},
        "sample_count": {"type": "integer", "minimum": 0},
        "dispersion": {"type": "number", "minimum": 0},
        "main_commit": {"type": "string"},
        "mainline_order": {"type": "integer", "minimum": 0},
        "branch_ref_delta": {"type": "number"},
        "idempotency_key": {"type": "string"},
        "quality": {"type": "string", "enum": ["verified", "provisional", "suspect", "invalid"]},
        "definition_version": {"type": "string"},
        "missing_before": {"type": "boolean"},
        "artifact_ref": {"type": "string"},
        "measurement_scope": {"type": "string"},
        "ratio": {
          "type": "object",
          "additionalProperties": false,
          "required": ["numerator", "denominator"],
          "properties": {
            "numerator": {"type": "number"},
            "denominator": {"type": "number", "exclusiveMinimum": 0},
            "denominator_id": {"type": "string"},
            "population_id": {"type": "string"}
          }
        }
      }
    }
  }
}
```
