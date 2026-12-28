"""Record the consuming project's NixOS driver lifecycle and final evidence."""

import atexit
import datetime
import functools
import importlib.abc
import importlib.machinery
import json
import os
import sys
import threading
import time
import traceback
from pathlib import Path


def write_receipt(path, receipt):
    temporary = path.with_suffix(".json.partial")
    with temporary.open("w") as stream:
        json.dump(receipt, stream)
        stream.flush()
        os.fsync(stream.fileno())
    temporary.replace(path)


def check_upgrade(directory, policy):
    report = directory / "upgrade-result.json"
    if not policy["expectsUpgradeResult"] and not os.path.lexists(report):
        return
    try:
        if report.is_symlink() or not report.is_file():
            raise ValueError("missing or non-regular report")
        data = json.loads(report.read_text())
        if not isinstance(data, dict) or data.keys() != {"version", "mode", "job", "required", "warnings"}:
            raise ValueError("expected version, mode, job, required and warnings")
        if type(data["version"]) is not int or data["version"] != 1 or data["mode"] != "upgrade":
            raise ValueError("expected a version 1 upgrade report")
        if not isinstance(data["job"], str) or not data["job"].strip() or data["required"] != "passed":
            raise ValueError("expected a named job with passed required checks")
        warnings = data["warnings"]
        if not isinstance(warnings, list) or not all(isinstance(w, str) and w.strip() for w in warnings):
            raise ValueError("warnings must be a list of nonblank strings")
        if policy["strictUpgrade"] and warnings:
            raise ValueError("strict checks require an empty warnings list")
        allowed = policy["allowedUpgradeWarnings"]
        if allowed is not None and not set(warnings).issubset(allowed):
            raise ValueError("warnings include an undeclared diagnostic")
    except (OSError, ValueError) as error:
        message = f"upgrade-result.json validation failed: {error}"
        with (directory / "driver-error.log").open("a") as log:
            print(message, file=log)
        path = directory / "driver-result.json"
        if path.is_file() and not path.is_symlink():
            receipt = json.loads(path.read_text())
            if receipt.get("outcome") in ("passed", "unconfirmed"):
                receipt["outcome"] = "failed"
                write_receipt(path, receipt)
        sys.exit(message)


def install(Driver):
    directory = Path(os.environ.pop("VM_TEST_EVIDENCE"))
    run_id = os.environ.pop("VM_TEST_RUN_ID")
    lock = threading.RLock()
    foreground = threading.Event()
    collected = threading.Event()
    capture_started = False
    receipt = {
        "version": 1,
        "test_run_id": run_id,
        "phase": "initializing",
        "test_started": False,
        "outcome": "unconfirmed",
        "collection": {"state": "pending"},
    }

    def save(**changes):
        with lock:
            receipt.update(changes)
            receipt["updated"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
            write_receipt(directory / "driver-result.json", receipt)

    def failed(outcome):
        with lock:
            if receipt["outcome"] != "timed_out":
                save(outcome=outcome)
        with (directory / "driver-error.log").open("a") as stream:
            traceback.print_exc(file=stream)

    def capture(driver):
        nonlocal capture_started
        with lock:
            owner = not capture_started
            capture_started = True
        if not owner:
            collected.wait(30)
            return
        deadline = time.monotonic() + 30
        deadline_error = "diagnostic collection deadline exceeded"
        results = []
        result_lock = threading.Lock()
        closed = False
        save(collection={"state": "collecting"})

        def run_guest(machine):
            guest_deadline = min(deadline, time.monotonic() + 10)
            holder = {}

            def invoke():
                try:
                    budget = guest_deadline - time.monotonic()
                    if budget <= 0:
                        raise TimeoutError(deadline_error)
                    holder["result"] = machine.execute(
                        "systemctl --failed --no-pager; journalctl -b -n 150 --no-pager",
                        timeout=datetime.timedelta(seconds=budget),
                    )
                except BaseException as exc:
                    holder["error"] = exc

            worker = threading.Thread(target=invoke, daemon=True)
            worker.start()
            worker.join(max(0, guest_deadline - time.monotonic()))
            if worker.is_alive():
                raise TimeoutError("guest diagnostic command timed out")
            if "error" in holder:
                raise holder["error"]
            return holder.get("result")

        def plan(machine):
            # Register every applicable item before the worker can stall or
            # exhaust the shared budget between actions.
            actions = []

            def expect(name, action=None, *, error=None):
                item = {"node": machine.name, "name": name}
                results.append(item)
                if action is None:
                    item.update(state="unavailable", error=error)
                else:
                    actions.append((item, action))

            process = getattr(machine, "process", None)
            running = process is not None and process.poll() is None
            expect("state", lambda: {"running": running, "guest_ready": machine.is_up()})
            if not running:
                return actions
            expect("screenshot", lambda: machine.screenshot(f"final-{machine.name}.png"))
            if not getattr(machine, "booted", False):
                expect("guest", error="VM startup has not completed")
            elif not getattr(machine, "connected", False):
                expect("guest", error="guest shell backdoor is not connected")
            elif foreground.is_set():
                expect("guest", error="test driver is using the guest shell backdoor")
            else:
                expect("guest", lambda: run_guest(machine))
            return actions

        def node(actions):
            for item, action in actions:
                if time.monotonic() >= deadline:
                    return
                try:
                    update = {"state": "complete", "result": action()}
                except BaseException as error:
                    update = {"state": "unavailable", "error": str(error)}
                with result_lock:
                    if closed:
                        return
                    item.update(update)

        threads = []
        try:
            for machine in driver.machines:
                thread = threading.Thread(target=node, args=(plan(machine),), daemon=True)
                threads.append(thread)
                thread.start()
            for thread in threads:
                thread.join(max(0, deadline - time.monotonic()))
            with result_lock:
                closed = True
                pending = sum(thread.is_alive() for thread in threads)
            for item in results:
                if "state" not in item:
                    item.update(state="unavailable", error=deadline_error)
            complete = sum(item["state"] == "complete" for item in results)
            if pending == 0 and complete == len(results):
                state = "complete"
            else:
                state = "partial" if complete else "unavailable"
            report = {"state": state, "unfinished_nodes": pending, "items": results}
            (directory / "driver-diagnostics.json").write_text(json.dumps(report))
            save(collection={"state": state}, phase="finished")
        except BaseException:
            failed(receipt["outcome"])
            save(collection={"state": "unavailable"}, phase="finished")
        finally:
            collected.set()

    save()

    def process_exited():
        if receipt["phase"] != "finished":
            save(phase="finished", outcome="driver_failed", collection={"state": "unavailable"})

    atexit.register(process_exited)
    try:
        for name in ("__init__", "__enter__", "__exit__", "test_script", "run_tests", "terminate_test"):
            if not callable(getattr(Driver, name, None)):
                raise RuntimeError(f"NixOS driver lacks lifecycle method {name}")

        def wrap(name, before=None, success=None, failure=None, after=None):
            original = getattr(Driver, name)

            @functools.wraps(original)
            def observed(driver, *args, **kwargs):
                try:
                    if before:
                        before(driver)
                    value = original(driver, *args, **kwargs)
                    if success:
                        success(driver)
                    return value
                except BaseException:
                    if failure:
                        failure(driver)
                    raise
                finally:
                    if after:
                        after(driver)

            setattr(Driver, name, observed)

        def initialization_failed(driver):
            failed("driver_failed")
            capture(driver)

        def script_started(driver):
            save(phase="script", test_started=True)

        terminate = Driver.terminate_test

        def timeout(driver):
            with lock:
                if receipt["outcome"] != "unconfirmed":
                    return
                save(outcome="timed_out")
            capture(driver)
            terminate(driver)

        def before_release(driver):
            timer = getattr(driver, "race_timer", None)
            if timer:
                timer.cancel()
                if timer is not threading.current_thread() and timer.is_alive():
                    timer.join()
            capture(driver)

        def run_finished(driver):
            with lock:
                if receipt["outcome"] == "unconfirmed":
                    save(outcome="passed")

        def run_failed(driver):
            with lock:
                if receipt["outcome"] == "unconfirmed":
                    failed("driver_failed")

        wrap("__init__", failure=initialization_failed)
        wrap("__enter__", success=lambda _: save(phase="ready"), failure=initialization_failed)
        wrap("test_script", before=script_started, failure=lambda _: failed("failed"))
        wrap("run_tests", before=lambda _: foreground.set(), success=run_finished,
             failure=run_failed, after=lambda _: foreground.clear())
        Driver.terminate_test = timeout
        wrap("__exit__", before=before_release)
    except BaseException:
        failed("driver_failed")
        save(phase="finished", collection={"state": "unavailable"})
        # sitecustomize exceptions are otherwise ignored by Python.
        os._exit(1)


class DriverObserver(importlib.abc.MetaPathFinder):
    def find_spec(self, fullname, path=None, target=None):
        if fullname != "test_driver.driver":
            return None
        spec = importlib.machinery.PathFinder.find_spec(fullname, path, target)
        if spec is None or spec.loader is None:
            return None
        loader = spec.loader

        class ObservedLoader(importlib.abc.Loader):
            def create_module(self, spec):
                return loader.create_module(spec)

            def exec_module(self, module):
                loader.exec_module(module)
                install(module.Driver)

        spec.loader = ObservedLoader()
        sys.meta_path.remove(self)
        return spec


if __name__ == "__main__" and sys.argv[1] == "--check-upgrade":
    check_upgrade(Path(sys.argv[2]), json.loads(sys.argv[3]))
elif os.environ.get("VM_TEST_EVIDENCE") and os.environ.get("VM_TEST_RUN_ID"):
    # Nix's Python wrapper adds its locked dependencies after sitecustomize.
    # Attach when that wrapper imports the driver, before constructing it.
    sys.meta_path.insert(0, DriverObserver())
