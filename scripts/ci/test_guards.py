"""scripts/ci/guards.sh runs every guard, whatever fails, and fails when any guard did."""
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

GUARDS = Path(__file__).with_name("guards.sh")
LABELS = re.findall(r"^\s*ci_run '([^']+)'", GUARDS.read_text(encoding="utf-8"), re.M)

# Stands in for common.sh: a step records its label, and fails when FAILING names it.
COMMON = """ci_run_step() {
  printf '%s\\n' "$1" >> "$RAN"
  case "|$FAILING|" in *"|$1|"*) return 1 ;; esac
}
"""


class GuardsTests(unittest.TestCase):
    def run_guards(self, *failing):
        with tempfile.TemporaryDirectory(prefix="guards-") as temp:
            root = Path(temp)
            shutil.copyfile(GUARDS, root / "guards.sh")
            (root / "common.sh").write_text(COMMON)
            ran = root / "ran"
            env = dict(os.environ, RAN=str(ran), FAILING="|".join(failing), CI_BASE_SHA="base")
            result = subprocess.run([host_bash.bash(), str(root / "guards.sh")], env=env, capture_output=True,
                                    text=True, timeout=60)
            return result, ran.read_text().splitlines()

    def test_all_guards_pass(self):
        result, ran = self.run_guards()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(ran, LABELS)
        self.assertNotIn("failed", result.stdout)

    def test_a_failed_guard_does_not_stop_the_later_ones_and_still_fails_the_run(self):
        first, middle, last = LABELS[0], LABELS[len(LABELS) // 2], LABELS[-1]
        for failing in ((first,), (last,), (first, middle, last)):
            with self.subTest(failing=failing):
                result, ran = self.run_guards(*failing)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertEqual(ran, LABELS)
                self.assertEqual(result.stdout.split("Repository guards: ")[1].splitlines(),
                                 ["{0} failed".format(len(failing)), *("  " + label for label in failing)])


if __name__ == "__main__":
    unittest.main()
