#!/usr/bin/env python3
"""Node-side isolated SQLite/WAL check and opt-in private Wick rollback copy.

No network, service changes, installs, or access to configuration values.
The backup covers the selected core files only, not agent workspaces/history on disk.
"""
import argparse
import datetime
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import sqlite3
import stat
import tempfile
import time
from urllib.parse import quote


CORE = ("config.json", "models.json", "built-commit", "pq/bundle", "pq/public.key", "pq/private.key")
HEADROOM = 256 << 20


def private_path(home, candidate):
    home = home.resolve(strict=True)
    # Termux's home is inside /data. Never place key material on shared storage,
    # even if the user mapped an internal-looking symlink to it.
    if str(home).startswith(("/storage/", "/sdcard", "/mnt/media_rw/")):
        raise ValueError("choose an internal app-private home")
    path = candidate.resolve(strict=True)
    if not path.is_relative_to(home):
        raise ValueError("Wick home must stay inside the private home")
    return path


def tmpfs_path(candidate):
    try:
        p = candidate.resolve(strict=True)
        if not p.is_dir():
            return False
        matching = []
        for line in Path("/proc/self/mountinfo").read_text().splitlines():
            left, right = line.split(" - ", 1)
            mount = left.split()[4]
            mount = re.sub(r"\\([0-7]{3})", lambda m: chr(int(m.group(1), 8)), mount)
            mp = Path(mount)
            if p.is_relative_to(mp):
                matching.append((len(mp.parts), right.split()[0]))
        return bool(matching) and max(matching, key=lambda m: m[0])[1] == "tmpfs"
    except (IndexError, OSError, ValueError):
        return False


def uri(p):
    return "file:" + quote(str(p), safe="/") + "?mode=ro"


def tidy_dir(d):
    fd = os.open(d, os.O_DIRECTORY | os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def sha(p):
    h = hashlib.sha256()
    with p.open("rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


def db_copy(source, dest):
    deadline = time.monotonic() + 45

    def progress(*_):
        if time.monotonic() > deadline:
            raise TimeoutError("SQLite backup exceeded its quiet window")

    s, d = None, None
    try:
        s = sqlite3.connect(uri(source), uri=True, timeout=2)
        d = sqlite3.connect(dest, timeout=2)
        s.backup(d, pages=128, progress=progress, sleep=0.02)
    finally:
        if d:
            d.close()
        if s:
            s.close()
    c = sqlite3.connect(uri(dest), uri=True, timeout=2)
    try:
        if c.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
            raise ValueError("SQLite integrity check failed")
        tables = c.execute("SELECT count(*) FROM sqlite_schema WHERE type='table'").fetchone()[0]
    finally:
        c.close()
    os.chmod(dest, 0o600)
    with dest.open("rb") as f:
        os.fsync(f.fileno())
    return tables


def synthetic_check(home):
    with tempfile.TemporaryDirectory(prefix=".wick-device-fixture-", dir=home) as d:
        source, output = Path(d) / "fixture.sqlite", Path(d) / "restored.sqlite"
        db = sqlite3.connect(source)
        try:
            if db.execute("PRAGMA journal_mode=WAL").fetchone()[0] != "wal":
                raise ValueError("SQLite WAL did not enable")
            db.execute("CREATE TABLE canary(v TEXT)")
            db.execute("INSERT INTO canary VALUES('committed')")
            db.commit()
            db.execute("INSERT INTO canary VALUES('uncommitted')")
            db_copy(source, output)
            copy = sqlite3.connect(uri(output), uri=True)
            try:
                if copy.execute("SELECT v FROM canary").fetchall() != [("committed",)]:
                    raise ValueError("fixture did not preserve committed SQLite state")
            finally:
                copy.close()
        finally:
            db.rollback()
            db.close()


def core_backup(home, source):
    db = source / "wick.db"
    if not stat.S_ISREG(db.lstat().st_mode):
        raise ValueError("expected a regular Wick database")
    selected = []
    for name in CORE:
        p = source / name
        if not p.exists() and not p.is_symlink():
            continue
        if p.is_symlink() or p.resolve(strict=True) != p or not stat.S_ISREG(p.lstat().st_mode):
            raise ValueError("a core file traverses a symbolic link or is not regular")
        selected.append(name)
    # Pin the entire config/key set before taking the SQLite snapshot so a
    # concurrent key rotation cannot silently produce an unusable rollback.
    def fingerprint(p):
        info = p.lstat()
        if not stat.S_ISREG(info.st_mode) or p.resolve(strict=True) != p:
            raise ValueError("rollback input is no longer a regular local file")
        if info.st_size > (32 << 20):
            raise ValueError("rollback config/key file exceeds its backup limit")
        return (info.st_dev, info.st_ino, info.st_size, info.st_mtime_ns, sha(p))

    pinned = {name: fingerprint(source / name) for name in selected}
    estimated = 32 * 1048576 + db.stat().st_size + sum(meta[2] for meta in pinned.values())
    if shutil.disk_usage(home).free - estimated < HEADROOM:
        raise ValueError("insufficient free space for a private backup")
    backup_root = home / ".wick-controlplane-backups"
    backup_root.mkdir(mode=0o700, exist_ok=True)
    if backup_root.is_symlink() or stat.S_IMODE(backup_root.stat().st_mode) != 0o700:
        raise ValueError("backup directory must be private (0700)")
    stage = Path(tempfile.mkdtemp(prefix=".partial-", dir=backup_root))
    try:
        tables = db_copy(db, stage / "wick.db")
        if tables <= 0:
            raise ValueError("database backup has no tables")
        hashes = {"wick.db": sha(stage / "wick.db")}
        for name in selected:
            p, q = source / name, stage / name
            q.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            with p.open("rb") as a, q.open("xb") as b:
                shutil.copyfileobj(a, b, 1 << 20)
                b.flush()
                os.fsync(b.fileno())
            copied_hash = sha(q)
            if copied_hash != pinned[name][-1] or fingerprint(p) != pinned[name]:
                raise ValueError("a core file changed across the SQLite backup")
            hashes[name] = copied_hash
        for name in CORE:
            if name not in pinned and ((source / name).exists() or (source / name).is_symlink()):
                raise ValueError("a core file appeared across the SQLite backup")
        if any(fingerprint(source / name) != meta for name, meta in pinned.items()):
            raise ValueError("a core file changed before final verification")
        manifest = {"scope": "core-only", "sqlite_integrity": "ok", "tables": tables,
                    "files_sha256": hashes, "additional_workspace_files_backed_up": False}
        with (stage / "manifest.json").open("x") as f:
            json.dump(manifest, f, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        for directory, _, _ in os.walk(stage, topdown=False):
            tidy_dir(directory)
        stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%S%fZ")
        target = backup_root / ("wick-core-" + stamp)
        if target.exists():
            raise FileExistsError("unexpected existing backup")
        stage.rename(target)
        tidy_dir(backup_root)
        return {"backup": str(target), "scope": "core-only", "sqlite_integrity": "ok", "tables": tables, "files": len(hashes)}
    finally:
        if stage.exists():
            shutil.rmtree(stage)


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--wick-home", type=Path, default=Path.home() / ".wick-agent")
    parser.add_argument("--scratch", type=Path, default=Path("/dev/shm"))
    parser.add_argument("--backup", action="store_true", help="write a local, core-only rollback snapshot")
    args = parser.parse_args()
    home = Path.home().resolve(strict=True)
    if str(home).startswith(("/storage/", "/sdcard", "/mnt/media_rw/")):
        parser.error("refusing shared external storage")
    try:
        synthetic_check(home)
        report = {"machine": platform.machine(), "sqlite": sqlite3.sqlite_version,
                  "synthetic_wal_restore": "pass", "snapshot_scratch_tmpfs": tmpfs_path(args.scratch),
                  "snapshot_fallback_allowed": False}
        if args.backup:
            report.update(core_backup(home, private_path(home, args.wick_home)))
    except (OSError, sqlite3.Error, TimeoutError, ValueError) as err:
        parser.exit(1, "device preflight stopped: " + str(err) + "\n")
    print(json.dumps(report, sort_keys=True))


if __name__ == "__main__":
    main()
