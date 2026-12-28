"""Unit tests for HarmonyOS Hvigor diagnostic stream filtering."""

import importlib.util
import io
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock


MODULE_PATH = Path(__file__).resolve().parent / "harmony_diagnostics.py"
SPEC = importlib.util.spec_from_file_location("harmony_diagnostics_under_test", MODULE_PATH)
diag = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(diag)

WARNING = diag.INVALID_MONITOR


class ChunkedStream:
    def __init__(self, chunks):
        self._chunks = list(chunks)

    def read1(self, _size):
        if not self._chunks:
            return b""
        return self._chunks.pop(0)


class FakeProcess:
    def __init__(self, chunks, returncode):
        self.stdout = ChunkedStream(chunks)
        self.returncode = returncode

    def __enter__(self):
        return self

    def __exit__(self, exc_type, exc, tb):
        return False


class ForwardTests(unittest.TestCase):
    def _run_forward(self, chunks):
        raw_out = io.BytesIO()
        stdout = io.TextIOWrapper(raw_out, encoding="utf-8")
        with mock.patch.object(sys, "stdout", stdout):
            count = diag.forward(ChunkedStream(chunks))
            stdout.flush()
        return count, raw_out.getvalue()

    def test_counts_diagnostic_split_across_read1_chunks_and_preserves_stdout(self):
        split_at = len(WARNING) // 2
        chunks = [b"compiling\n", WARNING[:split_at], WARNING[split_at:], b"\ndone\n"]
        count, emitted = self._run_forward(chunks)
        self.assertEqual(count, 1)
        self.assertEqual(emitted, b"".join(chunks))

    def test_strips_sgr_and_general_csi_sequences_even_when_split(self):
        chunks = [
            b"\x1b[33m\x1b[2K",
            WARNING[:14],
            b"\x1b[",
            b"1;31m",
            WARNING[14:30],
            b"\x1b[?25h",
            WARNING[30:],
            b"\x1b[0m\n",
            b"clean \x1b[1Gline\n",
        ]
        count, emitted = self._run_forward(chunks)
        self.assertEqual(count, 1)
        self.assertEqual(emitted, b"".join(chunks))

    def test_counts_diagnostic_overwritten_by_carriage_return_redraw(self):
        chunks = [
            b"step 1\r",
            WARNING,
            b"\rstep 2 done",
        ]
        count, emitted = self._run_forward(chunks)
        self.assertEqual(count, 1)
        self.assertEqual(emitted, b"".join(chunks))

    def test_counts_diagnostic_at_eof_without_newline(self):
        chunks = [WARNING]
        count, emitted = self._run_forward(chunks)
        self.assertEqual(count, 1)
        self.assertEqual(emitted, WARNING)


class MainTests(unittest.TestCase):
    def _run_main(self, process=None, popen_error=None):
        raw_out = io.BytesIO()
        stdout = io.TextIOWrapper(raw_out, encoding="utf-8")
        stderr = io.StringIO()
        kwargs = {"side_effect": popen_error} if popen_error else {"return_value": process}
        with mock.patch.object(sys, "argv", ["harmony_diagnostics.py", "assembleHap"]), \
                mock.patch.object(sys, "stdout", stdout), \
                mock.patch.object(sys, "stderr", stderr), \
                mock.patch.object(diag.subprocess, "Popen", **kwargs):
            code = diag.main()
            stdout.flush()
        return code, raw_out.getvalue(), stderr.getvalue()

    def test_clean_zero_exit_passes(self):
        code, emitted, err = self._run_main(FakeProcess([b"BUILD SUCCESSFUL\n"], 0))
        self.assertEqual(code, 0)
        self.assertEqual(emitted, b"BUILD SUCCESSFUL\n")
        self.assertEqual(err, "")

    def test_zero_exit_with_invalid_monitor_fails(self):
        code, _, err = self._run_main(FakeProcess([b"\x1b[33m", WARNING, b"\x1b[0m\n"], 0))
        self.assertEqual(code, 1)
        self.assertIn("1 invalid @Monitor diagnostics", err)

    def test_nonzero_exit_takes_precedence_over_monitor_diagnostic(self):
        code, _, err = self._run_main(FakeProcess([WARNING, b"\n"], 7))
        self.assertEqual(code, 7)
        self.assertEqual(err, "")

    def test_negative_returncode_becomes_signal_exit_code(self):
        code, _, err = self._run_main(FakeProcess([b"killed\n"], -15))
        self.assertEqual(code, 143)
        self.assertEqual(err, "")

    def test_missing_hvigorw_returns_127(self):
        code, _, err = self._run_main(popen_error=FileNotFoundError("hvigorw not found"))
        self.assertEqual(code, 127)
        self.assertIn("could not start hvigorw", err)

    def _read_until(self, stream, needle, timeout=5.0):
        deadline = time.monotonic() + timeout
        buf = b""
        seen = []
        fd = stream.fileno()
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                self.fail(f"timed out waiting for {needle!r}; saw {seen!r} partial={buf!r}")
            ready, _, _ = select.select([fd], [], [], remaining)
            if not ready:
                self.fail(f"timed out waiting for {needle!r}; saw {seen!r} partial={buf!r}")
            chunk = os.read(fd, 4096)
            if not chunk:
                self.fail(f"stream ended before {needle!r}; saw {seen!r} partial={buf!r}")
            buf += chunk
            while b"\n" in buf:
                line, buf = buf.split(b"\n", 1)
                text = line.decode("utf-8", "replace").strip()
                seen.append(text)
                if text == needle:
                    return

    def _run_term_resistant_case(self, send_signal):
        with tempfile.TemporaryDirectory() as root:
            terms = Path(root) / "terms"
            hvigorw = Path(root) / "hvigorw"
            hvigorw.write_text(
                "#!/bin/sh\n"
                f"trap 'echo x >> {terms}; echo trapped; sleep 0.3; exit 42' TERM\n"
                "echo ready\n"
                "while :; do sleep 0.05; done\n",
                encoding="utf-8",
            )
            hvigorw.chmod(0o755)
            env = dict(os.environ, PATH=f"{root}:{os.environ.get('PATH', '')}")
            proc = subprocess.Popen(
                [sys.executable, str(MODULE_PATH), "assembleHap"],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                env=env,
                start_new_session=True,
            )
            try:
                self._read_until(proc.stdout, "ready")
                send_signal(proc)
                self._read_until(proc.stdout, "trapped")
                # Wrapper must remain alive while the TERM-resistant child is still finishing.
                time.sleep(0.1)
                self.assertIsNone(proc.poll())
                code = proc.wait(timeout=5)
                self.assertEqual(code, 42)
                self.assertEqual(terms.read_text(encoding="utf-8").splitlines(), ["x"])
            finally:
                if proc.poll() is None:
                    os.killpg(proc.pid, signal.SIGKILL)
                    proc.wait(timeout=5)
                proc.stdout.close()
                proc.stderr.close()

    def test_sigterm_killpg_keeps_wrapper_alive_and_delivers_once(self):
        self._run_term_resistant_case(lambda proc: os.killpg(proc.pid, signal.SIGTERM))

    def test_signal_handler_restored_on_popen_error(self):
        before_handler = signal.getsignal(signal.SIGTERM)
        code, _, err = self._run_main(popen_error=FileNotFoundError("hvigorw not found"))
        self.assertEqual(code, 127)
        self.assertIn("could not start hvigorw", err)
        self.assertIs(signal.getsignal(signal.SIGTERM), before_handler)

    def test_sigterm_before_popen_aborts_without_spawning_hvigorw(self):
        before_handler = signal.getsignal(signal.SIGTERM)
        real_signal = signal.signal
        delivered = False

        def signal_and_interrupt(signum, handler):
            nonlocal delivered
            previous = real_signal(signum, handler)
            if signum == signal.SIGTERM and not delivered:
                delivered = True
                os.kill(os.getpid(), signal.SIGTERM)
            return previous

        stderr = io.StringIO()
        with mock.patch.object(sys, "argv", ["harmony_diagnostics.py", "assembleHap"]), \
                mock.patch.object(sys, "stderr", stderr), \
                mock.patch.object(diag.signal, "signal", side_effect=signal_and_interrupt), \
                mock.patch.object(diag.subprocess, "Popen") as popen:
            code = diag.main()
        self.assertEqual(code, 128 + int(signal.SIGTERM))
        self.assertEqual(stderr.getvalue(), "")
        popen.assert_not_called()
        self.assertIs(signal.getsignal(signal.SIGTERM), before_handler)


if __name__ == "__main__":
    unittest.main()
