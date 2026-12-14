"""Read-only snapshot transfer deadline and unchanged safety-boundary regressions."""
import base64
import gzip
import hashlib
import importlib.util
import json
from pathlib import Path
import signal
import subprocess
from types import SimpleNamespace
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("daily_collection_transport", HERE / "run.py")
report = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(report)


class CollectionTransportTests(unittest.TestCase):
    def launch(self, *, bad_checksum=False, force_timeout=False):
        payload = json.dumps({"date": "2026-12-14", "fixture": True}).encode()
        checksum = "0" * 64 if bad_checksum else hashlib.sha256(payload).hexdigest()
        envelope = json.dumps({"encoding": "gzip+base64", "sha256": checksum,
            "payload": base64.b64encode(gzip.compress(payload)).decode()}).encode()
        calls = []

        class Process:
            pid = 424242
            returncode = 0

            def __init__(self, command, **kwargs):
                self.command = command
                self.output = kwargs["stdout"]
                self.count = 0
                assert kwargs["start_new_session"] is True

            def communicate(self, input=None, timeout=None):
                self.count += 1
                calls.append(timeout)
                if self.count == 1:
                    assert "--cutoff-hour 20" in self.command[-1]
                    assert "--audit-only" in self.command[-1]
                    assert "--core-errors" in self.command[-1]
                    if force_timeout or timeout < 700:
                        raise subprocess.TimeoutExpired(self.command, timeout)
                    self.output.write(envelope)
                    self.output.flush()
                return None, None

        return Process, calls

    def collect(self):
        return report.collect_remote(SimpleNamespace(ssh="fixture"),
            Path(__file__).resolve().parents[0], "2026-12-14",
            audit_only=True, cutoff_hour=20, core_errors=True)

    def test_slow_transfer_has_bounded_1800_second_budget(self):
        process, calls = self.launch()
        with patch.object(Path, "is_file", return_value=True), patch.object(report.subprocess, "Popen", process):
            self.assertEqual(self.collect(), {"date": "2026-12-14", "fixture": True})
        self.assertEqual(calls, [1800])

    def test_timeout_still_stops_only_owned_ssh_group(self):
        process, calls = self.launch(force_timeout=True)
        with patch.object(Path, "is_file", return_value=True), patch.object(report.subprocess, "Popen", process), patch.object(report.os, "killpg") as kill:
            with self.assertRaisesRegex(RuntimeError, "exceeded 1800s"):
                self.collect()
        kill.assert_called_once_with(424242, signal.SIGTERM)
        self.assertEqual(calls, [1800, 15])

    def test_transfer_still_rejects_bad_checksum(self):
        process, _ = self.launch(bad_checksum=True)
        with patch.object(Path, "is_file", return_value=True), patch.object(report.subprocess, "Popen", process):
            with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                self.collect()


if __name__ == "__main__":
    unittest.main()
