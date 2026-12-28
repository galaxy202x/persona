Ingest one structured, verified code-scale or performance-benchmark report and let the server recompute current value, baseline, trend and freshness. No shell command or arbitrary script is executed. Repeating the same idempotency_key with identical content returns the earlier result; different content conflicts. Collection authorization is required. Pass artifact facts, series IDs, values, measurement time, environment, sample count, commit range and file scope only.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "tenure_id", "cycle_id", "artifact_id", "source_ref", "kind", "measured_at"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "cycle_id": {"type": "string"},
    "artifact_id": {"type": "string", "maxLength": 160},
    "idempotency_key": {"type": "string", "maxLength": 256},
    "source_ref": {"type": "string", "maxLength": 1024},
    "kind": {"type": "string", "enum": ["code_scale_report", "benchmark_report"]},
    "measured_at": {"type": "string", "format": "date-time"},
    "main_commit": {"type": "string"},
    "base_commit": {"type": "string"},
    "mainline_order": {"type": "integer", "minimum": 0},
    "definition_version": {"type": "string"},
    "code_scale": {
      "type": "object",
      "additionalProperties": false,
      "required": ["file_scope", "values"],
      "properties": {
        "file_scope": {"type": "string", "maxLength": 512},
        "values": {
          "type": "object",
          "minProperties": 1,
          "additionalProperties": {"type": "number"}
        }
      }
    },
    "benchmark": {
      "type": "object",
      "additionalProperties": false,
      "required": ["env_fingerprint", "sample_count"],
      "properties": {
        "env_fingerprint": {"type": "string"},
        "sample_count": {"type": "integer", "minimum": 1},
        "dispersion": {"type": "number", "minimum": 0},
        "p50": {
          "type": "object",
          "minProperties": 1,
          "additionalProperties": {"type": "number"}
        },
        "p95": {
          "type": "object",
          "minProperties": 1,
          "additionalProperties": {"type": "number"}
        }
      }
    }
  }
}
```
