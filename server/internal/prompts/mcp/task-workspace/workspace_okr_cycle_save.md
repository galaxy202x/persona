Create or update a direction OKR cycle and its key-result judgments, metric, environment-series and measurement definitions. Use expected_revision 0 to create and the current revision to update. Activating a cycle requires target_accepted. Key results (`key_results`, at most 8 ordered entries) are the lead's judgments: each needs a stable unique `id`, a one-sentence `title`, a closed `status` of `met`/`partial`/`not_met`/`paused`, `acceptance` and `reason`; `gap` may be empty when met, and `next` is plain text without date fields. Omit `key_results` on an update to keep the stored list unchanged (older callers do not delete it); send an empty array to clear it. Metric definitions are optional: a cycle may carry key results with no metrics, and `metric_ids` on a key result may only reference metrics defined on the same cycle. Give each metric its baseline, optional target and definition_version, and each series its env_fingerprint, role and positive expected_cadence (nanoseconds). To configure automated collection, draft a versioned measurement definition (script, declared_read_scope, fact_spec and expected_cadence); it runs only after owner approval, and any change requires fresh approval.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "cycle", "metrics"],
  "properties": {
    "direction_id": {"type": "string"},
    "tenure_id": {"type": "string"},
    "expected_revision": {"type": "integer", "minimum": 0},
    "cycle": {
      "type": "object",
      "additionalProperties": false,
      "required": ["id", "title", "phase", "status", "period_start", "period_end"],
      "properties": {
        "id": {"type": "string"},
        "title": {"type": "string"},
        "objective": {"type": "string"},
        "phase": {"type": "string", "enum": ["planning", "tracking", "review", "closed"]},
        "status": {"type": "string", "enum": ["draft", "active", "paused", "completed", "archived"]},
        "period_start": {"type": "string", "format": "date-time"},
        "period_end": {"type": "string", "format": "date-time"},
        "previous_cycle_id": {"type": "string"},
        "key_results": {
          "type": "array",
          "maxItems": 8,
          "description": "Lead judgments for this cycle. Omit on update to preserve; empty array clears.",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["id", "title", "status", "acceptance", "reason"],
            "properties": {
              "id": {"type": "string", "maxLength": 128},
              "title": {"type": "string", "maxLength": 200},
              "status": {"type": "string", "enum": ["met", "partial", "not_met", "paused"]},
              "acceptance": {"type": "string", "maxLength": 2000},
              "reason": {"type": "string", "maxLength": 2000},
              "gap": {"type": "string", "maxLength": 2000},
              "next": {"type": "string", "maxLength": 2000},
              "evidence": {
                "type": "array",
                "maxItems": 10,
                "items": {
                  "type": "object",
                  "additionalProperties": false,
                  "required": ["title", "url"],
                  "properties": {
                    "title": {"type": "string", "maxLength": 200},
                    "url": {"type": "string", "maxLength": 2048}
                  }
                }
              },
              "verified_commit": {"type": "string", "maxLength": 128},
              "verified_at": {"type": "string", "format": "date-time"},
              "metric_ids": {"type": "array", "items": {"type": "string"}, "uniqueItems": true}
            }
          }
        }
      }
    },
    "key_results": {
      "type": "array",
      "maxItems": 8,
      "description": "Lead judgments for this cycle. Omit on update to preserve; empty array clears.",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "title", "status", "acceptance", "reason"],
        "properties": {
          "id": {"type": "string", "maxLength": 128},
          "title": {"type": "string", "maxLength": 200},
          "status": {"type": "string", "enum": ["met", "partial", "not_met", "paused"]},
          "acceptance": {"type": "string", "maxLength": 2000},
          "reason": {"type": "string", "maxLength": 2000},
          "gap": {"type": "string", "maxLength": 2000},
          "next": {"type": "string", "maxLength": 2000},
          "evidence": {
            "type": "array",
            "maxItems": 10,
            "items": {
              "type": "object",
              "additionalProperties": false,
              "required": ["title", "url"],
              "properties": {
                "title": {"type": "string", "maxLength": 200},
                "url": {"type": "string", "maxLength": 2048}
              }
            }
          },
          "verified_commit": {"type": "string", "maxLength": 128},
          "verified_at": {"type": "string", "format": "date-time"},
          "metric_ids": {"type": "array", "items": {"type": "string"}, "uniqueItems": true}
        }
      }
    },
    "metrics": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "title", "direction", "definition_version"],
        "properties": {
          "id": {"type": "string"},
          "title": {"type": "string"},
          "unit": {"type": "string"},
          "statistic": {"type": "string"},
          "direction": {"type": "string", "enum": ["lower_is_better", "higher_is_better"]},
          "baseline": {"type": "number"},
          "target": {"type": "number"},
          "definition_version": {"type": "string"},
          "measurement_scope": {"type": "string"},
          "ratio_scope": {
            "type": "object",
            "additionalProperties": false,
            "required": ["numerator_id", "denominator_id"],
            "properties": {
              "numerator_id": {"type": "string"},
              "denominator_id": {"type": "string"},
              "population_id": {"type": "string"}
            }
          }
        }
      }
    },
    "series": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "metric_id", "env_fingerprint", "role", "expected_cadence"],
        "properties": {
          "id": {"type": "string"},
          "metric_id": {"type": "string"},
          "env_fingerprint": {"type": "string"},
          "role": {"type": "string", "enum": ["primary", "control", "history"]},
          "baseline_observation_id": {"type": "string"},
          "expected_cadence": {"type": "integer", "minimum": 1},
          "stale_after": {"type": "integer", "minimum": 0}
        }
      }
    },
    "measurement": {
      "type": "object",
      "additionalProperties": false,
      "required": ["version", "expected_cadence", "declared_read_scope", "script", "fact_spec"],
      "properties": {
        "version": {"type": "string"},
        "expected_cadence": {"type": "integer", "minimum": 300000000000},
        "declared_read_scope": {
          "type": "array",
          "minItems": 1,
          "items": {"type": "string"}
        },
        "script": {
          "type": "object",
          "additionalProperties": false,
          "required": ["interpreter", "source", "directory", "timeout_seconds"],
          "properties": {
            "machine_id": {"type": "string"},
            "interpreter": {"type": "string", "enum": ["/bin/sh"]},
            "source": {"type": "string"},
            "args": {"type": "array", "items": {"type": "string"}},
            "directory": {"type": "string"},
            "timeout_seconds": {"type": "integer", "minimum": 1, "maximum": 120}
          }
        },
        "fact_spec": {
          "type": "object",
          "additionalProperties": false,
          "required": ["version", "row_key", "population_id", "columns", "reductions"],
          "properties": {
            "version": {"type": "string"},
            "row_key": {"type": "string"},
            "population_id": {"type": "string"},
            "columns": {"type": "array", "minItems": 1, "items": {"type": "object"}},
            "reductions": {"type": "array", "minItems": 1, "items": {"type": "object"}}
          }
        }
      }
    }
  }
}
```
