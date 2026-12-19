import json
from pathlib import Path
import sqlite3
import tempfile
import unittest
from unittest import mock

import device_preflight as check


class DevicePreflightTest(unittest.TestCase):
    def test_real_sqlite_synthetic_wal_backup(self):
        with tempfile.TemporaryDirectory() as td:
            check.synthetic_check(Path(td))
            self.assertEqual(list(Path(td).iterdir()), [])
            self.assertFalse(check.tmpfs_path(Path("/proc")))

    def test_key_rotation_during_live_database_copy_is_rejected(self):
        with tempfile.TemporaryDirectory() as td:
            home = Path(td).resolve()
            source = home / ".wick-agent"
            (source / "pq").mkdir(parents=True)
            key = source / "pq" / "private.key"
            key.write_text("fixture-key-before")
            with sqlite3.connect(source / "wick.db") as db:
                db.execute("CREATE TABLE canary(v TEXT)")
            actual = check.db_copy

            def rotate_during_copy(src, dst):
                result = actual(src, dst)
                key.write_text("fixture-key-after")
                return result

            with mock.patch.object(check, "db_copy", side_effect=rotate_during_copy):
                with self.assertRaisesRegex(ValueError, "changed across"):
                    check.core_backup(home, source)
            self.assertEqual(list((home / ".wick-controlplane-backups").iterdir()), [])

    def test_private_core_copy_and_symlink_denial(self):
        with tempfile.TemporaryDirectory() as td:
            home = Path(td).resolve()
            source = home / ".wick-agent"
            source.mkdir()
            db = sqlite3.connect(source / "wick.db")
            db.execute("CREATE TABLE c(v TEXT)")
            db.execute("INSERT INTO c VALUES('synthetic')")
            db.commit()
            db.close()
            (source / "config.json").write_text('{"synthetic":true}')
            result = check.core_backup(home, check.private_path(home, source))
            target = Path(result["backup"])
            self.assertEqual(target.stat().st_mode & 0o777, 0o700)
            self.assertEqual(result["sqlite_integrity"], "ok")
            self.assertEqual(result["scope"], "core-only")
            metadata = json.loads((target / "manifest.json").read_text())
            self.assertEqual(metadata["files_sha256"]["wick.db"], check.sha(target / "wick.db"))
            self.assertFalse(metadata["additional_workspace_files_backed_up"])
            external = home / "unrelated"
            external.write_text("unchanged")
            (source / "models.json").symlink_to(external)
            with self.assertRaises(ValueError):
                check.core_backup(home, source)
            self.assertEqual(external.read_text(), "unchanged")


if __name__ == "__main__":
    unittest.main()
