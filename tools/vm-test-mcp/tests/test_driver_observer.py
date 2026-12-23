"""Exercise lifecycle observation against the project's locked NixOS driver."""

import importlib.util
import json
import os
import shutil
import subprocess
import tempfile
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock


def machine(name, *, running=True, booted=True, connected=True):
    return SimpleNamespace(
        name=name,
        process=SimpleNamespace(poll=lambda: None if running else 0),
        booted=booted,
        connected=connected,
        is_up=Mock(return_value=running),
        screenshot=Mock(side_effect=lambda filename: filename),
        execute=Mock(return_value=(0, "journal")),
    )


class DriverLifecycle(unittest.TestCase):
    def test_driver_receipts_and_original_outcomes(self):
        driver = shutil.which("nixos-test-driver")
        self.assertIsNotNone(driver, "the locked nixos-test-driver is required")
        observer = Path(os.environ.get("VM_TEST_OBSERVER", Path(__file__).resolve().parents[1] / "internal" / "submit"))
        cases = [
            ("passed", "print('script completed')", 30, True),
            ("failed", "raise AssertionError('controlled script failure')", 30, True),
            ("driver_failed", None, 30, False),
            ("timed_out", "import time\ntime.sleep(60)", 1, True),
        ]
        for outcome, script, deadline, started in cases:
            with self.subTest(outcome=outcome), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                output = root / "evidence"
                output.mkdir()
                test_script = root / "script.py"
                if script is not None:
                    test_script.write_text(script)
                config = root / "driver.json"
                config.write_text(json.dumps({
                    "vms": {}, "containers": {}, "vlans": [],
                    "global_timeout": deadline, "enable_ssh_backdoor": False,
                    "test_script": str(test_script),
                }))
                env = dict(os.environ)
                env.update(
                    VM_TEST_EVIDENCE=str(output),
                    VM_TEST_RUN_ID="a" * 32,
                    PYTHONPATH=str(observer),
                    PYTHONDONTWRITEBYTECODE="1",
                    LOGFILE=str(output / "native-driver.xml"),
                )
                result = subprocess.run(
                    [driver, "--config", str(config), "-o", str(output)],
                    cwd=root, env=env, capture_output=True, text=True, timeout=45,
                )
                receipt_path = output / "driver-result.json"
                self.assertTrue(receipt_path.exists(), result.stderr)
                receipt = json.loads(receipt_path.read_text())
                self.assertEqual(receipt["outcome"], outcome, result.stderr)
                self.assertEqual(receipt["test_started"], started)
                self.assertEqual(receipt["phase"], "finished")
                self.assertEqual(receipt["test_run_id"], "a" * 32)
                self.assertEqual(result.returncode == 0, outcome == "passed", result.stderr)
                self.assertTrue((output / "driver-diagnostics.json").exists())
                if outcome in ("failed", "driver_failed"):
                    self.assertTrue((output / "driver-error.log").stat().st_size)

    def capture(self, machines, monotonic=time.monotonic):
        observer_dir = Path(
            os.environ.get(
                "VM_TEST_OBSERVER",
                Path(__file__).resolve().parents[1] / "internal" / "submit",
            )
        )
        spec = importlib.util.spec_from_file_location(
            "observer_under_test", observer_dir / "sitecustomize.py"
        )
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)

        module.time = SimpleNamespace(monotonic=monotonic)

        class SyntheticDriver:
            def __init__(self):
                self.machines = machines

            def __enter__(self):
                return self

            def __exit__(self, *_args):
                return False

            def test_script(self):
                pass

            def run_tests(self):
                self.test_script()

            def terminate_test(self):
                pass

        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "evidence"
            output.mkdir()
            os.environ["VM_TEST_EVIDENCE"] = str(output)
            os.environ["VM_TEST_RUN_ID"] = "b" * 32
            module.install(SyntheticDriver)
            with SyntheticDriver() as drv:
                drv.run_tests()

            report = json.loads((output / "driver-diagnostics.json").read_text())
            receipt = json.loads((output / "driver-result.json").read_text())
            self.assertEqual(receipt["outcome"], "passed")
            self.assertEqual(receipt["collection"]["state"], report["state"])
            by_key = {(item["node"], item["name"]): item for item in report["items"]}
            self.assertEqual(len(by_key), len(report["items"]))
            return report, by_key

    def test_progressive_capture_and_unconnected_backdoor_isolation(self):
        raw = machine("raw", connected=False)
        raw.execute.side_effect = AssertionError("execute must not be called without backdoor")
        hung = machine("hung")
        hang_event = threading.Event()

        def hang(*_args, **_kwargs):
            hang_event.wait(0.25)
            raise TimeoutError("backdoor hung")

        hung.execute.side_effect = hang
        report, by_key = self.capture([raw, hung])
        hang_event.set()
        raw.execute.assert_not_called()
        self.assertEqual(by_key[("raw", "state")]["state"], "complete")
        self.assertEqual(by_key[("raw", "screenshot")]["state"], "complete")
        self.assertEqual(by_key[("raw", "guest")]["state"], "unavailable")
        self.assertIn("backdoor", by_key[("raw", "guest")]["error"])
        self.assertEqual(by_key[("hung", "state")]["state"], "complete")
        self.assertEqual(by_key[("hung", "screenshot")]["state"], "complete")
        self.assertEqual(by_key[("hung", "guest")]["state"], "unavailable")
        self.assertEqual(report["state"], "partial")
        self.assertEqual(report["unfinished_nodes"], 0)

    def test_deadline_after_screenshot(self):
        # The collector starts its join at t=0. The node uses all 30s
        # taking its screenshot and exits before the join returns.
        clock = threading.local()

        def screenshot(filename):
            clock.elapsed = 30
            return filename

        for options, reason in [
            ({}, "deadline"),
            ({"booted": False}, "startup"),
            ({"connected": False}, "backdoor"),
        ]:
            with self.subTest(options=options):
                vm = machine("node", **options)
                vm.screenshot.side_effect = screenshot
                report, items = self.capture([vm], lambda: getattr(clock, "elapsed", 0))
                self.assertEqual(report["unfinished_nodes"], 0)
                self.assertEqual(report["state"], "partial")
                self.assertEqual(items["node", "state"]["state"], "complete")
                self.assertEqual(items["node", "screenshot"]["result"], "final-node.png")
                self.assertEqual(items["node", "guest"]["state"], "unavailable")
                self.assertIn(reason, items["node", "guest"]["error"])
                vm.execute.assert_not_called()

    def capture_while_blocked(self, vm, action):
        entered = threading.Event()
        release = threading.Event()
        owner = threading.current_thread()
        worker = None
        started = False

        def block(*_args):
            nonlocal worker
            worker = threading.current_thread()
            entered.set()
            release.wait(5)
            return True

        def monotonic():
            nonlocal started
            if not started:
                started = True
            elif threading.current_thread() is owner:
                self.assertTrue(entered.wait(5))
            return 30 if entered.is_set() else 0

        getattr(vm, action).side_effect = block
        try:
            return self.capture([vm], monotonic)
        finally:
            release.set()
            if worker is not None:
                worker.join(5)

    def test_deadline_while_node_is_working(self):
        for action, state in [("is_up", "unavailable"), ("screenshot", "partial")]:
            with self.subTest(action=action):
                vm = machine("node")
                report, items = self.capture_while_blocked(vm, action)
                self.assertEqual(report["unfinished_nodes"], 1)
                self.assertEqual(report["state"], state)
                for name in ("state", "screenshot", "guest"):
                    item = items["node", name]
                    if action == "screenshot" and name == "state":
                        self.assertEqual(item["state"], "complete")
                    else:
                        self.assertEqual(item["state"], "unavailable")
                        self.assertIn("deadline", item["error"])
                vm.execute.assert_not_called()

    def test_complete_capture_includes_only_applicable_items(self):
        stopped = machine("stopped", running=False)
        report, items = self.capture([stopped, machine("live")], lambda: 0)
        self.assertEqual(report["state"], "complete")
        self.assertEqual(report["unfinished_nodes"], 0)
        self.assertEqual(set(items), {
            ("stopped", "state"), ("live", "state"), ("live", "screenshot"), ("live", "guest")
        })
        self.assertTrue(all(item["state"] == "complete" for item in items.values()))
        self.assertFalse(items["stopped", "state"]["result"]["running"])
        self.assertEqual(items["live", "guest"]["result"], [0, "journal"])
        stopped.screenshot.assert_not_called()
        stopped.execute.assert_not_called()


if __name__ == "__main__":
    unittest.main()
