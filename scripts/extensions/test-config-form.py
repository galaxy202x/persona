#!/usr/bin/env python3
"""Tests for scripts/config_form.py: the configuration a hub accepts (#494), with the hub's own cases
(nwverse/persona server/internal/extension/schema_test.go). Run: python3 -I scripts/test-config-form.py."""
import importlib.util
import json
import math
import pathlib
import unittest

spec = importlib.util.spec_from_file_location('config_form', pathlib.Path(__file__).with_name('config_form.py'))
config_form = importlib.util.module_from_spec(spec)
spec.loader.exec_module(config_form)

FORM = json.loads('''{"type": "object", "properties": {
  "url": {"type": "string", "title": "地址", "format": "uri"},
  "mode": {"type": "string", "oneOf": [{"const": "fast", "title": "快"}, {"const": "safe", "title": "稳"}], "default": "safe"},
  "count": {"type": "integer", "minimum": 1, "maximum": 10, "default": 3},
  "ratio": {"type": "number", "minimum": 0, "maximum": 1},
  "on": {"type": "boolean"},
  "mail": {"type": "string", "format": "email"},
  "host": {"type": "string", "format": "hostname"},
  "code": {"type": "string", "pattern": "^[A-Z]{3}$", "minLength": 3, "maxLength": 3},
  "tags": {"type": "array", "items": {"type": "string", "enum": ["a", "b", "c"]}, "uniqueItems": true, "maxItems": 2},
  "proxy": {"type": "object", "properties": {"host": {"type": "string"}, "port": {"type": "integer", "default": 8080}}, "required": ["host"]},
  "machines": {"type": "array", "items": {"type": "string", "format": "machine", "x-os": ["darwin"]}, "x-confirm": "Sure?"}
}, "required": ["url"]}''')


def refused(schema, manifest=None):
    m = dict(manifest or {})
    m["configuration"] = schema
    try:
        config_form.check(m)
    except config_form.Refused as e:
        return str(e)
    return ""


class SubsetTests(unittest.TestCase):
    def test_the_hubs_form_is_accepted(self):
        self.assertEqual(refused(FORM), "")
        self.assertEqual(refused(None), "")
        self.assertEqual(refused({}), "")

    def test_what_the_hub_refuses_is_refused(self):
        # The hub's TestSchemaRefusesOutsideTheSubset, minus the duplicate-key case (manifest.load refuses that).
        for raw in (
            '{"type": "array"}',
            '{"type": "object", "properties": {}, "additionalProperties": true}',
            '{"type": "object", "properties": {"a": {"type": "string", "$ref": "#/x"}}}',
            '{"type": "object", "properties": {"a": {"anyOf": []}}}',
            '{"type": "object", "properties": {"a": {"type": "null"}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "minimum": 1}}}',
            '{"type": "object", "properties": {"a": {"type": "array", "items": {"type": "object", "properties": {}}}}}',
            '{"type": "object", "properties": {"a": {"type": "object", "properties": {"b": {"type": "object", "properties": {}}}}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "format": "date"}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "enum": [1]}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "default": 1}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "oneOf": [{"const": "x", "if": {}}]}}}',
            '{"type": "object", "properties": {"a": {"type": "string"}}, "required": ["b"]}',
            '{"type": "object", "properties": {"a b": {"type": "string"}}}',
            '{"type": "object", "properties": {"on": {"type": "boolean", "x-confirm": true}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "x-os": ["darwin"]}}}',
            '{"type": "object", "properties": {"a": {"type": "string", "format": "machine", "x-os": ["beos"]}}}',
            '{"type": "object", "properties": {"n": {"type": "integer", "default": 1.5}}}',
            '{"type": "object", "properties": {"n": {"type": "integer", "minimum": 2, "default": 1}}}',
            '{"type": "object", "properties": {"t": {"type": "array", "items": {"type": "string"}, "maxItems": 1, "default": ["a", "b"]}}}',
        ):
            self.assertTrue(refused(json.loads(raw)), raw)

    def test_x_speech_provider_root_directive_is_accepted_like_the_hub(self):
        # The Hub's ParseSchema root allowlist names x-speech-provider (nwverse/persona#31168); the volc package
        # binds the speech provider there. The modern/release mirror accepts the same root key.
        speech = {
            "type": "object",
            "x-speech-provider": {"credential": "key", "meeting_transcription": "volc"},
            "properties": {"read_answers": {"type": "boolean"}},
        }
        self.assertEqual(refused(speech), "")
        self.assertIsNone(config_form.check({"configuration": speech}, allow_section=True))
        # The pre-#14833 top-level compatibility mode mirrors an older Hub whose root allowlist lacks the key:
        # a top-level manifest carrying it must not pass the legacy schema gate.
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": speech}, allow_section=False)
        # An unknown root annotation stays refused in both modes.
        self.assertTrue(refused({"type": "object", "properties": {}, "x-unknown": {}}))
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": {"type": "object", "properties": {}, "x-unknown": {}}},
                              allow_section=False)

    def test_a_flat_object_list_is_accepted_like_the_hub_allows(self):
        # The Hub widened the subset in nwverse/persona#26303: one flat object item on a top-level list is a
        # plain object list (validateObjectList in kv_migration.go). larkx guest_dm_visitor_rules uses this shape.
        rules = {"type": "object", "properties": {"visitor_rules": {
            "type": "array", "maxItems": 32, "default": [],
            "items": {"type": "object", "required": ["sender_id", "rules"], "properties": {
                "sender_id": {"type": "string", "maxLength": 128},
                "chat_id": {"type": "string", "maxLength": 128},
                "rules": {"type": "string", "maxLength": 2000}}}}}}
        self.assertEqual(refused(rules), "")
        # The legacy pre-#14833 gate (allow_section=False) mirrors an older Hub that also predates object lists.
        legacy = dict(rules)
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": legacy}, allow_section=False)
        # The same field with a list-level default of objects still passes the Hub's default value check.
        with_default = json.loads(json.dumps(rules))
        with_default["properties"]["visitor_rules"]["default"] = [
            {"sender_id": "ou_a", "chat_id": "", "rules": "be brief"}]
        self.assertEqual(refused(with_default), "")

    def test_an_unbounded_or_nested_object_list_says_where(self):
        # weather up to 0.2.0 (#493) was refused because its object list had no maxItems; the Hub still refuses that.
        weather = {"type": "object", "properties": {"cities": {"type": "array", "items": {"type": "object", "properties": {
            "name": {"type": "string"}}}, "default": [{"name": "上海"}]}}}
        msg = refused(weather)
        self.assertIn("cities", msg)
        self.assertIn("maxItems", msg)
        # A nested object inside an item stays outside the subset and keeps the items path in the message.
        nested = {"type": "object", "properties": {"cities": {"type": "array", "maxItems": 8, "items": {"type": "object", "properties": {
            "geo": {"type": "object", "properties": {"lat": {"type": "string"}}}}}}}}
        msg = refused(nested)
        self.assertIn("cities.items", msg)
        self.assertIn("object only", msg)
        # The old string-list fix remains accepted.
        fixed = {"type": "object", "properties": {"cities": {"type": "array", "items": {"type": "string", "minLength": 1},
                                                            "maxItems": 8, "default": ["上海"]}}}
        self.assertEqual(refused(fixed), "")

    def test_object_list_bounds_match_the_hub(self):
        def schema_for(field):
            return {"type": "object", "properties": {"rows": field}}

        base_item = {"type": "object", "properties": {"name": {"type": "string"}}}
        # maxItems is required and bounded to 1..64.
        self.assertIn("maxItems", refused(schema_for({"type": "array", "items": base_item})))
        self.assertIn("maxItems", refused(schema_for({"type": "array", "maxItems": 0, "items": base_item})))
        self.assertIn("maxItems", refused(schema_for({"type": "array", "maxItems": 65, "items": base_item})))
        # Item fields must be scalar: an array field inside the object entry is refused.
        with_array = {"type": "array", "maxItems": 4, "items": {"type": "object", "properties": {
            "tags": {"type": "array", "items": {"type": "string"}}}}}
        self.assertIn("scalar fields only", refused(schema_for(with_array)))
        # Item defaults are forbidden by the Hub.
        item_default = {"type": "array", "maxItems": 4, "items": {"type": "object", "default": {"name": "x"},
                                                                  "properties": {"name": {"type": "string"}}}}
        self.assertIn("item", refused(schema_for(item_default)))
        # Between 1 and 16 item fields; an empty properties object is refused.
        empty_props = {"type": "array", "maxItems": 4, "items": {"type": "object", "properties": {}}}
        self.assertTrue(refused(schema_for(empty_props)))
        too_many = {"type": "array", "maxItems": 4, "items": {"type": "object", "properties": {
            "f%02d" % i: {"type": "string"} for i in range(17)}}}
        self.assertIn("16", refused(schema_for(too_many)))

    def test_an_invalid_pattern_only_go_reads_is_left_to_the_hub(self):
        self.assertEqual(refused({"type": "object", "properties": {"a": {"type": "string", "pattern": r"^\p{Han}+$"}}}), "")

    def test_section_hints_accept_valid_values_and_refuse_invalid_ones(self):
        valid = {"type": "object", "properties": {
            "url": {"type": "string", "format": "uri", "section": "connection"},
            "rules": {"type": "string", "section": "inbox"},
            "mention": {"type": "boolean", "section": "channel"},
            "retries": {"type": "integer", "section": "advanced"},
            "empty": {"type": "string", "section": ""},
            "nested": {"type": "object", "section": "advanced", "properties": {
                "host": {"type": "string", "section": "connection"},
                "plain": {"type": "string"},
            }},
        }}
        # The form parser checks the keyword itself. Catalog publishing checks the Hub build floor.
        self.assertEqual(refused(valid), "")
        self.assertEqual(refused({"type": "object", "properties": {"a": {"type": "string", "section": ""}}}), "")
        with self.assertRaises(config_form.Refused):
            config_form.check({"configuration": valid}, allow_section=False)
        for bad in ("general", "unknown", "Connection", "ADVANCED", " connection", "inbox "):
            err = refused({"type": "object", "properties": {"a": {"type": "string", "section": bad}}})
            self.assertIn("connection, channel, inbox or advanced", err, bad)
        for bad in (None, 123, True, False, [], {}):
            err = refused({"type": "object", "properties": {"a": {"type": "string", "section": bad}}})
            self.assertIn("section: a string", err, repr(bad))
        err = refused({"type": "object", "properties": {"g": {"type": "object", "properties": {
            "n": {"type": "string", "section": "bogus"}}}}})
        self.assertIn("g.n", err)
        self.assertIn("connection, channel, inbox or advanced", err)

    def test_model_and_effort_sibling_links(self):
        good = {"type": "object", "properties": {
            "routes": {
                "type": "array",
                "maxItems": 32,
                "default": [],
                "items": {
                    "type": "object",
                    "required": ["prefix"],
                    "properties": {
                        "prefix": {"type": "string"},
                        "launcher": {"type": "string", "format": "launcher"},
                        "machine": {"type": "string", "format": "machine"},
                        "model": {"type": "string", "format": "model", "x-launcher-field": "launcher", "x-machine-field": "machine"},
                        "effort": {"type": "string", "format": "effort", "x-model-field": "model"},
                    },
                },
            }
        }}
        self.assertEqual(refused(good), "")
        self.assertNotEqual(refused({"type": "object", "properties": {"model": {"type": "string", "format": "model"}}}), "")
        self.assertNotEqual(refused({"type": "object", "properties": {
            "launcher": {"type": "string", "format": "launcher"},
            "effort": {"type": "string", "format": "effort", "x-model-field": "launcher"},
        }}), "")


class ConfiguredTests(unittest.TestCase):
    def schema(self, **field):
        return {"type": "object", "properties": {"url": dict({"type": "string", "format": "uri"}, **field)}}

    def test_a_config_network_entry_needs_a_uri_field_without_default(self):
        self.assertEqual(refused(self.schema(), {"permissions": {"network": ["config:url", "example.com"]}}), "")
        self.assertEqual(refused(self.schema(), {"permissions": {"network": ["config:url:http"]}}), "")
        self.assertIn("has a default", refused(self.schema(default="https://example.com"), {"permissions": {"network": ["config:url"]}}))
        self.assertIn("no field", refused(self.schema(), {"permissions": {"network": ["config:other"]}}))
        self.assertIn("format uri", refused({"type": "object", "properties": {"url": {"type": "string"}}},
                                             {"permissions": {"network": ["config:url"]}}))
        self.assertIn("config:<field>", refused(self.schema(), {"permissions": {"network": ["config:"]}}))

    def test_a_secret_hint_is_one_the_hub_knows(self):
        self.assertEqual(refused(None, {"secrets": [{"name": "key", "hint": "last4"}]}), "")
        self.assertIn("hint", refused(None, {"secrets": [{"name": "key", "hint": "first4"}]}))


class ValidationBoundsAndTypeTests(unittest.TestCase):
    def test_non_finite_floats_are_refused_without_crashing(self):
        non_finite = (math.nan, math.inf, -math.inf)
        for field_type in ("integer", "number"):
            for bad in non_finite:
                with self.subTest(kind="default", field_type=field_type, value=bad):
                    schema = {"type": "object", "properties": {
                        "n": {"type": field_type, "minimum": 0, "maximum": 10, "default": bad}}}
                    self.assertIn("not a number", refused(schema))
                with self.subTest(kind="enum", field_type=field_type, value=bad):
                    schema = {"type": "object", "properties": {
                        "n": {"type": field_type, "enum": [bad]}}}
                    self.assertIn("not a number", refused(schema))
                for bound in ("minimum", "maximum"):
                    with self.subTest(kind=bound, field_type=field_type, value=bad):
                        schema = {"type": "object", "properties": {
                            "n": {"type": field_type, bound: bad}}}
                        self.assertIn("%s: a number" % bound, refused(schema))
                with self.subTest(kind="value_error", field_type=field_type, value=bad):
                    field = {"type": field_type, "minimum": 0, "maximum": 10}
                    self.assertEqual(config_form.value_error(field, bad), "not a number")

        # Finite values, integer-valued floats, and very large ints remain accepted without OverflowError.
        big = 10 ** 400
        for field, value in (
            ({"type": "integer", "minimum": 0, "maximum": 10}, 0),
            ({"type": "integer", "minimum": 0, "maximum": 10}, -0.0),
            ({"type": "integer", "minimum": 0, "maximum": 10}, 3.0),
            ({"type": "integer", "minimum": 0}, big),
            ({"type": "number", "minimum": 0, "maximum": 1}, 0.5),
            ({"type": "number", "minimum": 0}, big),
        ):
            with self.subTest(kind="valid_finite", field=field, value=value):
                self.assertEqual(config_form.value_error(field, value), "")
        self.assertEqual(refused({"type": "object", "properties": {"n": {"type": "integer", "minimum": 0, "maximum": big, "default": big}}}), "")
        self.assertEqual(config_form.value_error({"type": "integer"}, 1.5), "not a whole number")

    def test_uri_validation_rejects_malformed_uris_without_crashing(self):
        valid_uris = (
            "https://example.com",
            "http://127.0.0.1:3425",
            "http://[::1]:8080/path",
            "https://user:pass@example.com:443/a?b=1#c",
            "https://example.com:/path",
        )
        invalid_uris = (
            "http://[::1",
            "http://[::1]]",
            "https://example.com:notaport",
            "https://example.com:99999",
            "https://example.com:-1",
            "https://example.com:1:2",
            "http://@",
            "http://:80",
            "http://[]",
            "http://example.com\n",
            "http://example.com\r\n",
            "nope",
            "mailto:a@b.com",
        )
        field = {"type": "string", "format": "uri"}
        for uri in valid_uris:
            with self.subTest(valid=uri):
                self.assertEqual(config_form.value_error(field, uri), "")
                self.assertEqual(refused({"type": "object", "properties": {
                    "u": {"type": "string", "format": "uri", "default": uri}}}), "")
        for uri in invalid_uris:
            with self.subTest(invalid=uri):
                self.assertEqual(config_form.value_error(field, uri), "not a URI")
                self.assertIn("not a URI", refused({"type": "object", "properties": {
                    "u": {"type": "string", "format": "uri", "default": uri}}}))
                self.assertIn("not a URI", refused({"type": "object", "properties": {
                    "u": {"type": "string", "format": "uri", "enum": [uri]}}}))

    def test_enum_and_unique_items_distinguish_bool_from_numbers(self):
        # Direct JSON-typed deep equality checks.
        for a, b, want in (
            (True, True, True),
            (False, False, True),
            (True, False, False),
            (True, 1, False),
            (True, 1.0, False),
            (False, 0, False),
            (False, 0.0, False),
            (1, 1.0, True),
            (0, -0.0, True),
            ({"k": True}, {"k": 1}, False),
            ({"k": False}, {"k": 0}, False),
            ({"k": 1}, {"k": 1.0}, True),
            ({"a": 1, "b": True}, {"b": True, "a": 1.0}, True),
            ({"a": 1, "b": True}, {"b": 1, "a": 1}, False),
            ([True, 0], [1, False], False),
            ([1, [True, {"v": False}]], [1.0, [True, {"v": False}]], True),
            ([1, [True, {"v": False}]], [1.0, [1, {"v": 0}]], False),
            (math.nan, math.nan, False),
        ):
            with self.subTest(eq=(a, b)):
                self.assertIs(config_form._json_equal(a, b), want)

        # Enum must never confuse booleans with 0/1, while treating 1 and 1.0 as equal numbers.
        for field, value, want in (
            ({"type": "integer", "enum": [True]}, 1, "not one of its choices"),
            ({"type": "integer", "enum": [False]}, 0, "not one of its choices"),
            ({"type": "number", "enum": [True]}, 1.0, "not one of its choices"),
            ({"type": "number", "enum": [False]}, 0.0, "not one of its choices"),
            ({"type": "boolean", "enum": [0, 1]}, True, "not one of its choices"),
            ({"type": "boolean", "enum": [0, 1]}, False, "not one of its choices"),
            ({"type": "integer", "enum": [0, 1]}, True, "not a number"),
            ({"type": "integer", "enum": [0, 1]}, False, "not a number"),
            ({"type": "number", "enum": [1]}, 1.0, ""),
            ({"type": "integer", "enum": [1.0]}, 1, ""),
            ({"type": "boolean", "enum": [True]}, True, ""),
        ):
            with self.subTest(enum_case=(field, value)):
                self.assertEqual(config_form.value_error(field, value), want)

        self.assertIn("not a number", refused({"type": "object", "properties": {
            "n": {"type": "integer", "enum": [True]}}}))
        self.assertIn("not a number", refused({"type": "object", "properties": {
            "n": {"type": "number", "oneOf": [{"const": False, "title": "zero"}]}}}))

        # uniqueItems distinguishes booleans from 0/1 even inside nested objects and lists, while catching 1 vs 1.0.
        # Object-list schema where an object holds both boolean and numeric fields.
        obj_list = {
            "type": "array",
            "maxItems": 4,
            "uniqueItems": True,
            "items": {
                "type": "object",
                "fields": [
                    {"name": "flag", "type": "boolean", "required": False},
                    {"name": "n", "type": "number", "required": False},
                ],
            },
        }
        self.assertEqual(config_form.value_error(obj_list, [{"flag": True, "n": 1}, {"flag": False, "n": 0}]), "")
        self.assertEqual(config_form.value_error(obj_list, [{"n": 1}, {"n": 1.0}]), "item 2 is a duplicate")
        self.assertEqual(
            config_form.value_error(obj_list, [{"flag": True, "n": 1}, {"n": 1.0, "flag": True}]),
            "item 2 is a duplicate",
        )
        # Nested dict/list structures with mixed bool/int/float elements passed through uniqueItems.
        # Use a pass-through item field (unknown type skips item-type check) to isolate uniqueItems equality.
        raw_unique = {"type": "array", "uniqueItems": True, "items": {"type": "_any"}}
        for distinct in (
            [True, 1],
            [False, 0],
            [True, 1.0],
            [False, 0.0],
            [{"v": True}, {"v": 1}],
            [{"v": False}, {"v": 0}],
            [[True], [1]],
            [[{"a": False}], [{"a": 0}]],
        ):
            with self.subTest(distinct=distinct):
                self.assertEqual(config_form.value_error(raw_unique, distinct), "")
        for dup in (
            [True, True],
            [False, False],
            [1, 1.0],
            [{"v": 1}, {"v": 1.0}],
            [[{"a": True, "b": 0}], [{"b": 0.0, "a": True}]],
        ):
            with self.subTest(dup=dup):
                self.assertEqual(config_form.value_error(raw_unique, dup), "item 2 is a duplicate")

        # Full schema check for object-list default with uniqueItems.
        obj_list_schema = {"type": "object", "properties": {"rows": {
            "type": "array", "maxItems": 4, "uniqueItems": True,
            "items": {"type": "object", "properties": {
                "flag": {"type": "boolean"}, "n": {"type": "number"}}},
            "default": [{"flag": True, "n": 1}, {"flag": True, "n": 1.0}],
        }}}
        self.assertIn("duplicate", refused(obj_list_schema))

    def test_contradictory_bounds_are_refused(self):
        for field, needle in (
            ({"type": "integer", "minimum": 10, "maximum": 5}, "minimum: no more than maximum"),
            ({"type": "number", "minimum": 1.5, "maximum": 1.0}, "minimum: no more than maximum"),
            ({"type": "string", "minLength": 5, "maxLength": 3}, "minLength: no more than maxLength"),
            ({"type": "array", "items": {"type": "string"}, "minItems": 4, "maxItems": 2}, "minItems: no more than maxItems"),
            ({"type": "array", "items": {"type": "object", "properties": {"a": {"type": "string"}}}, "minItems": 4, "maxItems": 2}, "minItems: no more than maxItems"),
        ):
            with self.subTest(bad_bounds=field):
                self.assertIn(needle, refused({"type": "object", "properties": {"x": field}}))

        for field in (
            {"type": "integer", "minimum": 5, "maximum": 5, "default": 5},
            {"type": "number", "minimum": 1.5, "maximum": 1.5, "default": 1.5},
            {"type": "string", "minLength": 3, "maxLength": 3, "default": "abc"},
            {"type": "array", "items": {"type": "string"}, "minItems": 2, "maxItems": 2, "default": ["a", "b"]},
        ):
            with self.subTest(equal_bounds=field):
                self.assertEqual(refused({"type": "object", "properties": {"x": field}}), "")

    def test_model_and_effort_forbid_enum_oneof_and_validate_defaults(self):
        base = {
            "launcher": {"type": "string", "format": "launcher"},
            "model": {"type": "string", "format": "model", "x-launcher-field": "launcher"},
            "effort": {"type": "string", "format": "effort", "x-model-field": "model"},
        }
        # enum and oneOf are forbidden on format model and format effort (server/internal/extension/schema.go).
        for field_name in ("model", "effort"):
            for extra in ({"enum": ["high"]}, {"oneOf": [{"const": "high", "title": "High"}]}):
                props = json.loads(json.dumps(base))
                props[field_name].update(extra)
                with self.subTest(field=field_name, extra=extra):
                    self.assertIn("cannot be combined with enum or oneOf",
                                  refused({"type": "object", "properties": props}))

        # Valid model and effort defaults pass.
        for model_default in ("opus", "~vendor/model-latest", "qwen3:32b", "opus[1m]", "claude-x@20250101"):
            props = json.loads(json.dumps(base))
            props["model"]["default"] = model_default
            with self.subTest(valid_model=model_default):
                self.assertEqual(refused({"type": "object", "properties": props}), "")
        for effort_default in ("auto", "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"):
            props = json.loads(json.dumps(base))
            props["effort"]["default"] = effort_default
            with self.subTest(valid_effort=effort_default):
                self.assertEqual(refused({"type": "object", "properties": props}), "")

        # Invalid model and effort defaults fail like the Hub.
        for bad_model in ("", " opus", "-flag", "~", "~-bad", "bad model", "a" * 257):
            props = json.loads(json.dumps(base))
            props["model"]["default"] = bad_model
            with self.subTest(bad_model=bad_model):
                self.assertIn("not a model name", refused({"type": "object", "properties": props}))
        for bad_effort in ("", "bogus", "HIGH", " high"):
            props = json.loads(json.dumps(base))
            props["effort"]["default"] = bad_effort
            with self.subTest(bad_effort=bad_effort):
                self.assertIn("not an effort level", refused({"type": "object", "properties": props}))

    def test_object_list_refuses_reserved_id_property(self):
        schema = {"type": "object", "properties": {"rows": {
            "type": "array", "maxItems": 4,
            "items": {"type": "object", "properties": {"_id": {"type": "string"}, "name": {"type": "string"}}},
        }}}
        self.assertIn("_id: reserved", refused(schema))

    def test_check_configured_refuses_malformed_permissions_and_secrets_containers(self):
        schema = {"type": "object", "properties": {"url": {"type": "string", "format": "uri"}}}
        for manifest_extra, needle in (
            ({"permissions": ["config:url"]}, "permissions: an object"),
            ({"permissions": {"network": "config:url"}}, "permissions.network"),
            ({"secrets": {"key": "bad"}}, "secrets: a list"),
            ({"secrets": ["not-an-object"]}, "each entry must be an object"),
            ({"secrets": [{"name": "key", "hint": 123}]}, "hint"),
        ):
            with self.subTest(manifest_extra=manifest_extra):
                self.assertIn(needle, refused(schema, manifest_extra))


if __name__ == '__main__':
    unittest.main()
