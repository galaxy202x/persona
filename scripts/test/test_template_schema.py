"""schema/template.schema.json (#16772): templates hold to it, and the web app's parser reads the same parts.

    python3 scripts/test/test_template_schema.py

The valid cases are the built-in Default's shape (web/src/lib/templates.ts builtInTemplates), a template of one's own,
a native iOS console template (#17129) and a template with every part; the invalid ones must be refused. The validator
is the one of test_extension_schema.py.
"""

import json
import re
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_extension_schema import ANNOTATIONS, VALIDATED, Validator, unknown_keywords  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
SCHEMA = ROOT / "schema" / "template.schema.json"
PARSER = ROOT / "web" / "src" / "lib" / "templates.ts"

BASE = {"persona_template": 1, "id": "mine", "name": "Mine"}

VALID = {
    "default": {**BASE, "id": "default", "name": "Default", "description": "As it comes",
                "browser": {"phone_nav": "switch", "sidebar_icons": "monochrome", "modules_off": []},
                "navigation": {"pages": None}},
    "tab bar": {**BASE, "id": "my-console", "name": {"en": "My console", "zh-Hans": "我的控制台"},
                "browser": {"phone_nav": "tabs", "modules_off": ["health"]},
                "navigation": {"pages": {"order": [], "shown": [], "hidden": ["home", "todos"]}}},
    "native console": {**BASE, "id": "example-console",
                       "name": {"en": "Agent console", "zh-Hans": "Agent 控制台"},
                       "browser": {"phone_nav": "tabs", "main_chat": "plain", "agents_view": "active",
                                   "settings_view": "short", "sidebar_view": "agents"}},
    "max name": {**BASE, "name": "a" * 80},
    "every part": {**BASE, "navigation": {"start": "p:example/today"},
                   "extensions": {"example-ext": {"enabled": True, "config": {"agent": True}}},
                   "settings": [{"key": "assistant.main_tasks_quiet", "value": False},
                                {"key": "agents.hidden_dirs", "action": "add", "value": "~/scratch"}]},
}

INVALID = {
    "no version": {"id": "mine", "name": "Mine"},
    "another version": {**BASE, "persona_template": 2},
    "upper-case id": {**BASE, "id": "Mine"},
    "empty name": {**BASE, "name": ""},
    "name too long": {**BASE, "name": "a" * 81},
    "localized name too long": {**BASE, "name": {"en": "a" * 81}},
    "unknown language": {**BASE, "name": {"fr": "Le mien"}},
    "unknown part": {**BASE, "theme": "dark"},
    "unknown phone navigation": {**BASE, "browser": {"phone_nav": "bottom"}},
    "unknown browser look": {**BASE, "browser": {"font": "serif"}},
    "unknown native view": {**BASE, "browser": {"main_chat": "lean"}},
    "bad start page": {**BASE, "navigation": {"start": "../settings"}},
    "undeclared navigation.pages field": {**BASE, "navigation": {"pages": {"groups": [{"id": "u:1"}]}}},
    "extension secret": {**BASE, "extensions": {"x": {"secrets": {"token": "t"}}}},
    "setting without a value": {**BASE, "settings": [{"key": "k"}]},
    "unknown action": {**BASE, "settings": [{"key": "k", "action": "drop", "value": 1}]},
}


class TemplateSchemaTest(unittest.TestCase):
    def setUp(self):
        self.schema = json.loads(SCHEMA.read_text())
        self.v = Validator({SCHEMA.name: self.schema})

    def errors(self, value):
        return self.v.errors(self.schema, value, SCHEMA.name)

    def test_schema_keywords_are_known(self):
        self.assertEqual(unknown_keywords(self.schema, SCHEMA.name), set(), f"known: {sorted(VALIDATED | ANNOTATIONS)}")

    def test_valid_templates_hold_to_the_schema(self):
        for name, value in VALID.items():
            with self.subTest(case=name):
                self.assertEqual(self.errors(value), [])

    def test_invalid_templates_are_refused(self):
        for name, value in INVALID.items():
            with self.subTest(case=name):
                self.assertNotEqual(self.errors(value), [], f"{name} was accepted")

    def test_the_web_parser_reads_the_schema_parts(self):
        src = PARSER.read_text()
        known = re.search(r"const known = new Set\(\[([^\]]+)\]\)", src)
        self.assertIsNotNone(known, "parseTemplate's list of parts moved")
        parts = set(re.findall(r'"([a-z_]+)"', known.group(1)))
        self.assertEqual(parts, set(self.schema["$defs"]["Template"]["properties"]),
                         "web/src/lib/templates.ts and schema/template.schema.json name different parts")

    def test_name_and_description_limits_match_web_parser(self):
        src = PARSER.read_text()
        name_def = self.schema["$defs"]["LocalizedName"]["oneOf"]
        desc_def = self.schema["$defs"]["Localized"]["oneOf"]
        schema_name_max = name_def[0]["maxLength"]
        schema_desc_max = desc_def[0]["maxLength"]
        for lang, prop in name_def[1]["properties"].items():
            self.assertEqual(prop["maxLength"], schema_name_max, f"LocalizedName.{lang} maxLength")
        for lang, prop in desc_def[1]["properties"].items():
            self.assertEqual(prop["maxLength"], schema_desc_max, f"Localized.{lang} maxLength")
        name_match = re.search(r"const MAX_NAME_LENGTH = (\d+);", src)
        desc_match = re.search(r"const MAX_DESCRIPTION_LENGTH = (\d+);", src)
        self.assertIsNotNone(name_match, "MAX_NAME_LENGTH missing in web/src/lib/templates.ts")
        self.assertIsNotNone(desc_match, "MAX_DESCRIPTION_LENGTH missing in web/src/lib/templates.ts")
        self.assertEqual(int(name_match.group(1)), schema_name_max)
        self.assertEqual(int(desc_match.group(1)), schema_desc_max)


if __name__ == "__main__":
    unittest.main()
