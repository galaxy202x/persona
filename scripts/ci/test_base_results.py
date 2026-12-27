"""base_results.py: which answers of a go test command at a commit are kept, who may use them, and that callers at the
same time run it once (#42752)."""
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import textwrap
import time
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import base_results  # noqa: E402

COMMIT = "b" * 40
ARGV = ["go", "test", "-count=1", "-v", "-run", "^(TestA)$", "./internal/a"]
PASS = (0, "=== RUN   TestA\nsome log\n--- PASS: TestA (0.01s)\nPASS\nok  \texample.com/server/internal/a\t0.1s\n")
FAIL = (1, "=== RUN   TestA\n    a_test.go:3: secret detail\n--- FAIL: TestA (0.01s)\nFAIL\n"
           "FAIL\texample.com/server/internal/a\t0.1s\nFAIL\n")
SETTINGS = {"GOVERSION": "go1.99.0", "GOFLAGS": "-trimpath"}


class Compute:
    """A command that gives the listed answers in turn, the last one again and again, and counts its runs."""

    def __init__(self, *answers):
        self.answers, self.runs = list(answers), 0

    def __call__(self):
        self.runs += 1
        answer = self.answers[min(self.runs, len(self.answers)) - 1]
        if isinstance(answer, BaseException):
            raise answer
        return answer


@unittest.skipIf(base_results.fcntl is None, "answers are shared only where fcntl is")
class BaseResultsTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name) / "base-results"
        self.clock = 1_000_000.0

    def worktree(self, settings=SETTINGS, **env):
        """Another worktree's view of the shared directory."""
        def go_env(command, **_):
            return subprocess.CompletedProcess(command, 0, json.dumps(settings), "")
        with mock.patch.object(base_results.subprocess, "run", go_env):
            return base_results.BaseResults(self.directory, {"PATH": "/bin", **env}, now=lambda: self.clock)

    def ask(self, compute, worktree=None, commit=COMMIT, module="server", argv=ARGV):
        return (worktree or self.worktree()).run(commit, module, argv, compute)

    def test_a_second_worktree_reuses_a_pass(self):
        first, second = Compute(PASS), Compute(FAIL)
        self.ask(first)
        code, output = self.ask(second)
        self.assertEqual((1, 0), (first.runs, second.runs))
        self.assertEqual(("pass", []), base_results.outcome(code, output))

    def test_a_failure_is_kept_once_it_repeats(self):
        first, second = Compute(FAIL), Compute(PASS)
        self.assertEqual(FAIL, self.ask(first))
        code, output = self.ask(second)
        self.assertEqual((2, 0), (first.runs, second.runs))
        self.assertEqual(("fail", ["TestA"]), base_results.outcome(code, output))

    def test_a_failure_that_does_not_repeat_is_not_kept(self):
        self.assertEqual(FAIL, self.ask(Compute(FAIL, PASS)))
        second = Compute(PASS)
        self.ask(second)
        self.assertEqual(1, second.runs)

    def test_another_commit_command_module_or_environment_is_a_miss(self):
        self.ask(Compute(PASS))
        cases = {
            "commit": {"commit": "c" * 40},
            "command": {"argv": [*ARGV[:-1], "./internal/b"]},
            "race": {"argv": [*ARGV[:2], "-race", *ARGV[2:]]},
            "module": {"module": "sdk/go"},
            "go version": {"worktree": self.worktree({**SETTINGS, "GOVERSION": "go1.99.1"})},
            "build flags": {"worktree": self.worktree({**SETTINGS, "GOFLAGS": "-trimpath -tags=x"})},
            "a switch": {"worktree": self.worktree(PERSONA_SLOW_TESTS="1")},
            "database": {"worktree": self.worktree(PERSONA_TEST_DATABASE_URL="postgres://db.example.com/x_test")},
            "path": {"worktree": self.worktree(PATH="/usr/bin")},
        }
        for name, case in cases.items():
            with self.subTest(name):
                compute = Compute(PASS)
                self.ask(compute, **case)
                self.assertEqual(1, compute.runs)

    def test_a_switch_that_changes_what_a_test_does_is_a_miss_both_ways(self):
        # UPDATE_GOLDEN=1 writes the golden file and passes, so its pass must not answer a plain run; an outer
        # CI_BASE_SHA changes what a guard compares with; the others turn on a test that skips without them.
        for number, name in enumerate(("UPDATE_GOLDEN", "DOMAIN_LAYERS_UPDATE", "DOMAIN_LAYERS_MOVES", "CI_BASE_SHA",
                                       "PROMPTS_UPDATE", "UPDATE", "UPGRADE_AUDIT_MIN_CLIENT", "RAPID_SEED", "CCLIVE",
                                       "NOTIFY_EVAL_RUNS", "TEST_DENO_PATH", "WORKSPACE_BOARD_QA")):
            with self.subTest(name):
                commit = "%040x" % number
                switched, plain, other = Compute(PASS), Compute(PASS), Compute(PASS)
                self.ask(switched, self.worktree(**{name: "1"}), commit=commit)
                self.ask(plain, commit=commit)
                self.ask(other, self.worktree(**{name: "2"}), commit=commit)
                self.assertEqual((1, 1, 1), (switched.runs, plain.runs, other.runs))

    def test_a_worktrees_own_port_and_slot_settings_do_not_matter(self):
        self.ask(Compute(PASS), self.worktree(PERSONA_PORT="25410", PERSONA_HEAVY_SLOTS_GO="2"))
        second = Compute(PASS)
        self.ask(second, self.worktree(PERSONA_PORT="25420", PERSONA_PORT_RANGE="25420-25429"))
        self.assertEqual(0, second.runs)

    def test_an_unclear_answer_is_not_kept(self):
        unclear = {
            "timeout": (124, PASS[1]),
            "killed": (137, FAIL[1]),
            "go's own timeout": (1, "--- FAIL: TestA (9s)\npanic: test timed out after 9s\nFAIL\tx\t9s\n"),
            "panic": (1, "--- FAIL: TestA (0s)\npanic: boom\nFAIL\tx\t0s\n"),
            "build": (1, "FAIL\texample.com/server/internal/a [build failed]\n"),
            "skip": (0, "--- SKIP: TestA (0s)\nok  \tx\t0s\n"),
            "no test": (0, "testing: warning: no tests to run\nok  \tx\t0s [no tests to run]\n"),
            "no slot": (124, "heavy_slot: timed out after 45m waiting for a go slot (2 busy)\n"),
        }
        for name, answer in unclear.items():
            with self.subTest(name):
                self.assertEqual(answer, self.ask(Compute(answer)))
                self.assertEqual([], list(self.directory.glob("*.json")))

    def test_an_interrupted_run_keeps_nothing_and_frees_its_lock(self):
        with self.assertRaises(SystemExit):
            self.ask(Compute(SystemExit(143)))
        second = Compute(PASS)
        self.ask(second)
        self.assertEqual(1, second.runs)

    def test_a_wait_for_a_slot_does_not_make_the_answer_unclear(self):
        self.ask(Compute((0, "heavy_slot: got a go slot after 3s\n" + PASS[1])))
        self.assertEqual(1, len(list(self.directory.glob("*.json"))))

    def test_an_answer_expires(self):
        self.ask(Compute(PASS))
        self.clock += base_results.MAX_AGE
        second = Compute(PASS)
        self.ask(second)
        self.assertEqual(1, second.runs)

    def test_a_damaged_file_is_a_miss(self):
        self.ask(Compute(PASS))
        (kept,) = self.directory.glob("*.json")
        for text in ("", "[]", "{}", '{"commit": 1}'):
            with self.subTest(text):
                kept.write_text(text)
                self.assertIsNone(self.worktree().find(COMMIT, "server", ARGV))

    def test_only_the_newest_answers_stay(self):
        with mock.patch.object(base_results, "MAX_ENTRIES", 2):
            for age, name in enumerate("abcd"):
                self.ask(Compute(PASS), argv=[*ARGV[:-1], "./internal/" + name])
                newest = max(self.directory.glob("*.json"), key=lambda kept: kept.stat().st_mtime_ns)
                os.utime(newest, (age + 1, age + 1))
        kept = {json.loads(path.read_text())["command"][-1] for path in self.directory.glob("*.json")}
        self.assertEqual({"./internal/c", "./internal/d"}, kept)

    def test_the_file_is_private_and_holds_only_the_result_lines(self):
        self.ask(Compute(FAIL), self.worktree(PERSONA_TEST_DATABASE_URL="postgres://db.example.com/secret_test"))
        (kept,) = self.directory.glob("*.json")
        self.assertNotIn("secret", kept.read_text())
        self.assertEqual(0o600, stat.S_IMODE(kept.stat().st_mode))
        self.assertEqual(0o700, stat.S_IMODE(self.directory.stat().st_mode))

    def test_it_can_be_turned_off(self):
        self.ask(Compute(PASS))
        off = self.worktree(CHECK_FAST_BASE_RESULTS="0")
        compute = Compute(PASS)
        self.ask(compute, off)
        self.assertEqual((1, None), (compute.runs, off.find(COMMIT, "server", ARGV)))

    def test_without_an_answer_from_go_nothing_is_shared(self):
        self.ask(Compute(PASS), self.worktree({}))
        self.assertFalse(self.directory.exists())

    def test_a_caller_inside_a_slot_does_not_wait_for_the_lock(self):
        # The holder of the lock may be waiting for the slot this caller holds.
        def holder():
            inside = Compute(PASS)
            self.ask(inside, self.worktree(PERSONA_HEAVY_SLOT_HELD="go:1"))
            self.assertEqual(1, inside.runs)
            return PASS
        self.ask(holder)

    def test_callers_at_the_same_time_run_the_command_once(self):
        runs = self.directory.parent / "runs"
        script = textwrap.dedent("""
            import os, sys, time
            sys.path.insert(0, sys.argv[1])
            import base_results
            base_results.context = lambda env: {"go": "same"}
            def compute():
                with open(sys.argv[3], "a") as log:
                    log.write("run\\n")
                time.sleep(1)
                return 0, "--- PASS: TestA (0.01s)\\nok  \\tx\\t0.1s\\n"
            env = {}
            code, output = base_results.BaseResults(sys.argv[2], env).run("b" * 40, "server", ["go", "test"], compute)
            sys.exit(0 if base_results.outcome(code, output) == ("pass", []) else 1)
            """)
        callers = [subprocess.Popen([sys.executable, "-c", script, str(HERE), str(self.directory), str(runs)])
                   for _ in range(4)]
        self.assertEqual([0] * 4, [caller.wait(timeout=60) for caller in callers])
        self.assertEqual("run\n", runs.read_text())

    def test_a_holder_that_is_killed_frees_the_command(self):
        script = textwrap.dedent("""
            import sys, time
            sys.path.insert(0, sys.argv[1])
            import base_results
            base_results.context = lambda env: {"go": "same"}
            def compute():
                print("holding", flush=True)
                time.sleep(60)
            base_results.BaseResults(sys.argv[2], {}).run("b" * 40, "server", ["go", "test"], compute)
            """)
        holder = subprocess.Popen([sys.executable, "-c", script, str(HERE), str(self.directory)],
                                  stdout=subprocess.PIPE, text=True)
        self.addCleanup(holder.stdout.close)
        self.assertEqual("holding\n", holder.stdout.readline())
        holder.kill()
        holder.wait()
        with mock.patch.object(base_results, "context", lambda env: {"go": "same"}):
            waiting = base_results.BaseResults(self.directory, {})
        compute = Compute(PASS)
        started = time.monotonic()
        waiting.run(COMMIT, "server", ["go", "test"], compute)
        self.assertEqual(1, compute.runs)
        self.assertLess(time.monotonic() - started, 30)


if __name__ == "__main__":
    unittest.main()
