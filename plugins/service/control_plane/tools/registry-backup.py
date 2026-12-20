#!/usr/bin/env python3
"""Read-only, encrypted export of the Gate SQLite Durable Object registry."""
import argparse
import hashlib
import io
import os
from pathlib import Path
import re
import stat
import subprocess
import tempfile
import urllib.error
import urllib.parse
import urllib.request
import zipfile

MAX_BYTES = 64 * 1024 * 1024
BOOKMARK = re.compile(rb"[0-9a-f]{8}-[0-9a-f]{8}-[0-9a-f]{8}-[0-9a-f]{32}\n?")


class BackupError(Exception):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def read_token(path):
    # Do not follow symlinks or block on a FIFO. Never put the token in argv.
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    with os.fdopen(os.open(path, flags), "rb") as file:
        info = os.fstat(file.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
            raise BackupError("token file must be private and owned by the current user")
        token = file.read(513).strip()
    if not re.fullmatch(rb"[A-Za-z0-9_-]{20,256}", token):
        raise BackupError("invalid Cloudflare API token file")
    return token.decode("ascii")


def request_export(account, namespace, workspace, token, *, opener=None):
    if not re.fullmatch(r"[a-f0-9]{32}", account) or not re.fullmatch(r"[a-f0-9]{32}", namespace):
        raise BackupError("expected a 32-digit account ID and namespace ID")
    if not re.fullmatch(r"[A-Za-z0-9_-]{1,64}", workspace):
        raise BackupError("invalid workspace name")
    query = urllib.parse.urlencode({"durable_object_name": workspace})
    url = f"https://api.cloudflare.com/client/v4/accounts/{account}/workers/durable_objects/namespaces/{namespace}/export?{query}"
    req = urllib.request.Request(url, headers={"Accept": "application/zip", "Authorization": "Bearer " + token})
    try:
        with (opener or urllib.request.build_opener(NoRedirect)).open(req, timeout=30) as reply:
            if reply.status != 200 or reply.headers.get_content_type() != "application/zip":
                raise BackupError("export did not return a ZIP")
            data = reply.read(MAX_BYTES + 1)
    except urllib.error.HTTPError as err:
        raise BackupError(f"Cloudflare export refused (HTTP {err.code}); no backup saved") from None
    except (urllib.error.URLError, TimeoutError):
        raise BackupError("Cloudflare export did not complete; no backup saved") from None
    if len(data) > MAX_BYTES:
        raise BackupError("registry export exceeds the size limit")
    return data


def validate_archive(data):
    try:
        with zipfile.ZipFile(io.BytesIO(data)) as z:
            files = z.infolist()
            expected = {"main.sqlite", "main.sqlite-wal", "BOOKMARK.txt"}
            if len(files) != len(expected) or {entry.filename for entry in files} != expected:
                raise BackupError("registry export is incomplete or has unexpected entries")
            if sum(entry.file_size for entry in files) > MAX_BYTES:
                raise BackupError("expanded registry export exceeds the size limit")
            if z.getinfo("BOOKMARK.txt").file_size > 64 or not BOOKMARK.fullmatch(z.read("BOOKMARK.txt")):
                raise BackupError("registry export does not contain a valid recovery bookmark")
            with z.open("main.sqlite") as db:
                if db.read(16) != b"SQLite format 3\0":
                    raise BackupError("registry export lacks a SQLite database")
            if z.testzip() is not None:
                raise BackupError("registry export failed the ZIP integrity check")
    except (zipfile.BadZipFile, RuntimeError, OSError, EOFError):
        raise BackupError("invalid registry ZIP") from None


def save_encrypted(data, recipient_file, expected_fingerprint, output):
    # Pin the DER certificate. Only the public input is stored temporarily;
    # the registry bytes go to OpenSSL through a pipe, never a plaintext file.
    fp = expected_fingerprint.lower()
    if not re.fullmatch(r"[0-9a-f]{64}", fp):
        raise BackupError("expected the certificate's SHA-256 fingerprint")
    with open(recipient_file, "rb") as source:
        cert = source.read(65537)
    lines = cert.strip().splitlines()
    if (len(cert) > 65536 or len(lines) < 3 or lines[0] != b"-----BEGIN CERTIFICATE-----"
            or lines[-1] != b"-----END CERTIFICATE-----"
            or not all(re.fullmatch(rb"[A-Za-z0-9+/=]+", line) for line in lines[1:-1])):
        raise BackupError("supply exactly one PEM public certificate")
    inspected = subprocess.run(["openssl", "x509", "-inform", "PEM", "-outform", "DER"],
                               input=cert, capture_output=True, timeout=10, check=False)
    if inspected.returncode or hashlib.sha256(inspected.stdout).hexdigest() != fp:
        raise BackupError("recipient certificate does not match the expected fingerprint")
    with tempfile.TemporaryDirectory(prefix="wick-gate-cert-") as staging:
        pub = Path(staging) / "recipient.pem"
        pub.write_bytes(cert)
        valid = subprocess.run(["openssl", "x509", "-in", str(pub), "-checkend", "0", "-noout"],
                               capture_output=True, timeout=10, check=False)
        if valid.returncode:
            raise BackupError("recipient certificate is expired or invalid")
        with tempfile.NamedTemporaryFile(dir=output.parent, prefix=".gate-registry-", delete=False) as dest:
            partial = Path(dest.name)
            try:
                result = subprocess.run(["openssl", "cms", "-encrypt", "-binary", "-outform", "DER",
                                         "-aes-256-gcm", "-recip", str(pub),
                                         "-keyopt", "rsa_padding_mode:oaep",
                                         "-keyopt", "rsa_oaep_md:sha256",
                                         "-keyopt", "rsa_mgf1_md:sha256"],
                                        input=data, stdout=dest, stderr=subprocess.DEVNULL,
                                        timeout=60, check=False)
                if result.returncode or os.fstat(dest.fileno()).st_size == 0:
                    raise BackupError("registry encryption did not complete; an RSA recipient is required")
                dest.flush()
                os.fsync(dest.fileno())
                os.link(partial, output)  # atomic publish; never overwrite a prior backup
                fd = os.open(output.parent, os.O_DIRECTORY | os.O_RDONLY)
                try:
                    os.fsync(fd)
                finally:
                    os.close(fd)
            finally:
                partial.unlink(missing_ok=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--account", required=True)
    parser.add_argument("--namespace", required=True)
    parser.add_argument("--workspace", required=True)
    parser.add_argument("--token-file", type=Path, required=True)
    parser.add_argument("--recipient", type=Path, required=True, help="PEM RSA public certificate only")
    parser.add_argument("--fingerprint", required=True, help="independently verified SHA-256 certificate fingerprint, no colons")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        if args.output.suffix != ".cms" or args.output.exists() or args.output.is_symlink():
            raise BackupError("output must be a new .cms file")
        data = request_export(args.account, args.namespace, args.workspace, read_token(args.token_file))
        validate_archive(data)
        save_encrypted(data, args.recipient, args.fingerprint, args.output)
    except BackupError as err:
        parser.exit(1, f"Backup refused: {err}\n")
    except (OSError, subprocess.TimeoutExpired):
        parser.exit(1, "Backup failed: check file permissions, OpenSSL and the destination.\n")
    print("Encrypted registry backup written.")


if __name__ == "__main__":
    main()
