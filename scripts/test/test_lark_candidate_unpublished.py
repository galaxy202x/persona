"""The Lark extension candidate in server/extensions/lark is not published (docs/extensions/lark-migration.md, "Where
the candidate lives").

Extensions Publish packages every directory under the top-level extensions/ when main changes there. The candidate must
stay outside that directory, outside the paths that start the workflow, and outside the market's translations.
"""
from pathlib import Path
import json
import subprocess
import sys
import unittest


ROOT = Path(__file__).resolve().parents[2]
CANDIDATE = "server/extensions/lark/"


def publish_paths() -> list[str]:
    """The path filters of the workflow's push trigger."""
    lines = (ROOT / ".github/workflows/extensions-publish.yml").read_text(encoding="utf-8").splitlines()
    start = lines.index("    paths:") + 1
    out = []
    for line in lines[start:]:
        if not line.startswith("      - "):
            break
        out.append(line.removeprefix("      - ").strip("'\""))
    return out


class LarkCandidateUnpublishedTest(unittest.TestCase):
    def test_the_market_does_not_list_it(self):
        candidate = json.loads((ROOT / CANDIDATE / "manifest.json").read_text(encoding="utf-8"))["id"]
        ids = subprocess.run([sys.executable, "-I", "scripts/extensions/manifest.py", "ids"], cwd=ROOT, check=True,
                             capture_output=True, text=True).stdout.split()
        self.assertIn("larkx", ids)
        self.assertNotIn(candidate, ids)
        self.assertNotIn(candidate, json.loads((ROOT / "catalog/l10n.json").read_text(encoding="utf-8")))

    def test_changing_it_does_not_start_a_publication(self):
        paths = publish_paths()
        self.assertIn("extensions/**", paths)
        for path in paths:
            self.assertFalse(CANDIDATE.startswith(path.split("*")[0]), path)


if __name__ == "__main__":
    unittest.main()
