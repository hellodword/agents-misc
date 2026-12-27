from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
import warnings
from collections.abc import Callable
from pathlib import Path

GENERATED_MARKER = ".atlas-generated"


def _replace_with_backup(candidate: Path, target: Path) -> Path:
    backup = Path(tempfile.mkdtemp(prefix=f".{target.name}-backup-", dir=target.parent))
    try:
        os.replace(target, backup)
    except OSError:
        backup.rmdir()
        raise

    try:
        os.replace(candidate, target)
    except BaseException:
        try:
            os.replace(backup, target)
        except OSError as error:
            raise RuntimeError(
                f"failed to restore {target}, original directory remains at {backup}"
            ) from error
        raise
    return backup


def replace_directory(candidate: Path, target: Path) -> Path | None:
    if not target.exists():
        os.replace(candidate, target)
        return None

    completed = subprocess.run(
        [
            "mv",
            "-T",
            "--exchange",
            "--no-copy",
            "--",
            str(candidate),
            str(target),
        ],
        check=False,
        text=True,
        capture_output=True,
    )
    old = (
        candidate
        if completed.returncode == 0
        else _replace_with_backup(candidate, target)
    )
    try:
        shutil.rmtree(old)
    except OSError:
        return old
    return None


def build_directory_atomically(
    target: Path,
    populate: Callable[[Path], None],
    *,
    marker: str | None = None,
) -> Path | None:
    raw_target = Path(target)
    if marker is not None:
        if raw_target.is_symlink():
            raise ValueError(f"refusing to replace output symlink: {raw_target}")
        if raw_target.exists():
            if not raw_target.is_dir():
                raise ValueError(f"output is not a directory: {raw_target}")
            marker_path = raw_target / marker
            if any(raw_target.iterdir()) and (
                marker_path.is_symlink() or not marker_path.is_file()
            ):
                raise ValueError(
                    f"refusing to replace non-empty directory without a regular "
                    f"{marker} file: {raw_target}"
                )

    target = raw_target.resolve()
    target.parent.mkdir(parents=True, exist_ok=True)
    candidate = Path(
        tempfile.mkdtemp(prefix=f".{target.name}-generate-", dir=target.parent)
    )
    retained_old: Path | None = None
    try:
        populate(candidate)
        if marker is not None:
            (candidate / marker).write_text("codex-config-atlas\n", encoding="utf-8")
        retained_old = replace_directory(candidate, target)
        if retained_old is not None:
            warnings.warn(
                f"generated output installed but old output remains at {retained_old}",
                RuntimeWarning,
                stacklevel=2,
            )
        return retained_old
    finally:
        if candidate.exists() and candidate != retained_old:
            shutil.rmtree(candidate)
