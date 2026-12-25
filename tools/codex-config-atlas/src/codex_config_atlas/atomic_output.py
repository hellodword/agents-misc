from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
import warnings
from collections.abc import Callable
from pathlib import Path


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
) -> Path | None:
    target = target.resolve()
    target.parent.mkdir(parents=True, exist_ok=True)
    candidate = Path(
        tempfile.mkdtemp(prefix=f".{target.name}-generate-", dir=target.parent)
    )
    retained_old: Path | None = None
    try:
        populate(candidate)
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
