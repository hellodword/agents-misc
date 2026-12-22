#!/usr/bin/env python3
"""Inspect the actual Live ISO without mounting it or starting a VM."""

import ctypes
import pathlib
import subprocess
import sys
import tempfile


def run(
    *args: str, env: dict[str, str] | None = None
) -> subprocess.CompletedProcess[str]:
    result = subprocess.run(
        args, env=env, capture_output=True, text=True, errors="replace"
    )
    if result.returncode:
        detail = result.stderr.strip() or result.stdout.strip() or "no output"
        raise SystemExit(
            f"{args[0]} exited with status {result.returncode}: {detail[-2048:]}"
        )
    return result


def main() -> None:
    iso, system = sys.argv[1:]
    with tempfile.TemporaryDirectory() as directory:
        root = pathlib.Path(directory)
        run("xorriso", "-osirrox", "on", "-indev", iso, "-extract", "/", directory)
        assert (root / "nix-store.squashfs").is_file(), "missing compressed store"
        assert (root / "EFI/BOOT/BOOTX64.EFI").is_file(), "missing EFI loader"
        pvd = run("xorriso", "-indev", iso, "-pvd_info")
        assert "Volume Id    : VMTESTROUTER" in (pvd.stdout + pvd.stderr), (
            "missing VMTESTROUTER ISO volume label"
        )
        fstab = (pathlib.Path(system) / "etc/fstab").read_text()
        assert "/dev/disk/by-label/VMTESTROUTER" in fstab, (
            "missing VMTESTROUTER initrd mount in fstab"
        )
        grub = (root / "EFI/BOOT/grub.cfg").read_text()
        assert "init=" + system + "/init" in grub and "root=fstab" in grub
        # The default entry reads squashfs on demand rather than copying to RAM.
        first_boot = next(
            line for line in grub.splitlines() if line.strip().startswith("linux ")
        )
        assert "copytoram" not in first_boot
        listing = run("unsquashfs", "-ll", str(root / "nix-store.squashfs")).stdout
        for name in ("vm-test-router-helper", "VBoxService", "dnsmasq"):
            assert name in listing, f"missing runtime component: {name}"
        # A tool reachable only by the seed unit also appears in squashfs.
        # Policy updates run via Guest Control using the login profile.
        profile = {"PATH": str(pathlib.Path(system) / "sw/bin")}
        for command in (("ip", "-V"), ("nft", "--version"), ("conntrack", "--version")):
            run(*command, env=profile)
        config = pathlib.Path(system) / "etc/systemd/system/vm-test-seed.service"
        assert config.is_file(), "missing seed initialization unit"
        service = (
            pathlib.Path(system) / "etc/systemd/system/virtualbox.service"
        ).read_text()
        assert "vm-test-seed.service" in service
        executable = next(
            line.removeprefix("ExecStart=").split()[0]
            for line in service.splitlines()
            if line.startswith("ExecStart=")
        )
        runpath = run("patchelf", "--print-rpath", executable).stdout.strip().split(":")
        for library, symbol in (
            ("libpam.so.0", "pam_start"),
            ("libcrypt.so", "crypt_r"),
        ):
            candidates = [pathlib.Path(directory) / library for directory in runpath]
            found = next((file for file in candidates if file.is_file()), None)
            assert found is not None, f"Guest Control cannot find {library} in RUNPATH"
            assert getattr(ctypes.CDLL(str(found)), symbol), f"missing {symbol}"
        rules = pathlib.Path(system) / "etc/udev/rules.d"
        assert any(
            'SUBSYSTEM=="misc", KERNEL=="vboxguest", TAG+="systemd"' in rule.read_text()
            for rule in rules.glob("*.rules")
        ), "Guest Control device is missing its systemd udev tag"
    print("Live ISO EFI, squashfs, first boot and runtime content checks passed")


if __name__ == "__main__":
    main()
