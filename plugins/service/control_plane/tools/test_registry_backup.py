import email.message
import importlib.util
import hashlib
import io
from pathlib import Path
import shutil
import sqlite3
import subprocess
import tempfile
import unittest
import urllib.error
import zipfile

SPEC = importlib.util.spec_from_file_location("backup", Path(__file__).with_name("registry-backup.py"))
backup = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(backup)


def fixture(path, **extra):
    db_file = path / "fixture.sqlite"
    db_file.unlink(missing_ok=True)
    with sqlite3.connect(db_file) as conn:
        conn.execute("CREATE TABLE fixture (value TEXT)")
        conn.execute("INSERT INTO fixture VALUES ('fixture only')")
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w") as z:
        z.write(db_file, "main.sqlite")
        z.writestr("main.sqlite-wal", b"")
        z.writestr("BOOKMARK.txt", b"01000000-00000001-00000001-00000000000000000000000000000000\n")
        for name, value in extra.items():
            z.writestr(name, value)
    return output.getvalue()


class ExportTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name)

    def test_complete_and_incomplete_exports(self):
        backup.validate_archive(fixture(self.path))
        for value in [b"not archive", fixture(self.path, **{"INCOMPLETE.txt": b"incomplete"})]:
            with self.assertRaises(backup.BackupError):
                backup.validate_archive(value)

    def test_token_file_permissions_and_symlink(self):
        p = self.path / "api-token"
        p.write_text("a" * 40 + "\n")
        p.chmod(0o600)
        self.assertEqual(backup.read_token(p), "a" * 40)
        p.chmod(0o644)
        with self.assertRaises(backup.BackupError):
            backup.read_token(p)
        link = self.path / "link"
        link.symlink_to(p)
        with self.assertRaises(OSError):
            backup.read_token(link)

    def test_request_fixed_authority_and_scope(self):
        class Answer(io.BytesIO):
            status = 200
            headers = email.message.Message()
            headers["Content-Type"] = "application/zip"

        class API:
            def open(inner, request, timeout):
                self.assertEqual(request.get_method(), "GET")
                self.assertEqual(request.full_url,
                                 "https://api.cloudflare.com/client/v4/accounts/" + "a"*32 +
                                 "/workers/durable_objects/namespaces/" + "b"*32 +
                                 "/export?durable_object_name=fixture_workspace")
                self.assertEqual(request.get_header("Authorization"), "Bearer fixture")
                return Answer(b"zip")

        self.assertEqual(backup.request_export("a"*32, "b"*32, "fixture_workspace", "fixture", opener=API()), b"zip")
        with self.assertRaises(backup.BackupError):
            backup.request_export("a"*32, "b"*32, "fixture&different=1", "fixture", opener=API())
        self.assertIsNone(backup.NoRedirect().redirect_request(None, None, 302, "", {}, "https://example.com"))

    @unittest.skipUnless(shutil.which("openssl"), "OpenSSL is required for the encryption integration test")
    def test_encryption_round_trip_and_no_overwrite(self):
        pub = self.path / "recipient.pem"
        key = self.path / "recipient.key"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-noenc", "-days", "1",
                        "-subj", "/CN=Registry backup fixture", "-keyout", str(key), "-out", str(pub)],
                       capture_output=True, check=True)
        der = subprocess.run(["openssl", "x509", "-in", str(pub), "-outform", "DER"],
                             capture_output=True, check=True).stdout
        fp = hashlib.sha256(der).hexdigest()
        data = fixture(self.path)
        output = self.path / "export.cms"
        with self.assertRaises(backup.BackupError):
            backup.save_encrypted(data, pub, "A"*64, output)
        self.assertFalse(output.exists())
        backup.save_encrypted(data, pub, fp, output)
        self.assertEqual(output.stat().st_mode & 0o777, 0o600)
        original = output.read_bytes()
        self.assertNotIn(b"SQLite format 3", original)
        plain = subprocess.run(["openssl", "cms", "-decrypt", "-binary", "-inform", "DER", "-in", str(output),
                                "-recip", str(pub), "-inkey", str(key)], capture_output=True, check=True).stdout
        self.assertEqual(plain, data)
        tampered = bytearray(original)
        tampered[-1] ^= 1
        broken = self.path / "broken.cms"
        broken.write_bytes(tampered)
        self.assertNotEqual(subprocess.run(["openssl", "cms", "-decrypt", "-binary", "-inform", "DER",
                                           "-in", str(broken), "-recip", str(pub), "-inkey", str(key)],
                                          capture_output=True).returncode, 0)
        with self.assertRaises(FileExistsError):
            backup.save_encrypted(data, pub, fp, output)
        self.assertEqual(original, output.read_bytes())
        self.assertFalse(list(self.path.glob(".gate-registry-*")))


if __name__ == "__main__":
    unittest.main()
