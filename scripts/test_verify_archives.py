"""Offline release checks using synthetic headers, never runnable binaries."""
from contextlib import redirect_stdout
from hashlib import sha256
from io import BytesIO, StringIO
from pathlib import Path
from struct import pack
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import verify_archives as verify


def fixture(target):
    system, arch = target.split("/")
    arm = arch == "arm64"
    if system == "windows":
        header = b"MZ" + bytes(58) + pack("<I4sH", 64, b"PE\0\0", 0xAA64 if arm else 0x8664)
    elif system == "darwin":
        header = pack("<IIII", 0xFEEDFACF, 0x100000C if arm else 0x1000007, 0, 2)
    else:
        header = b"\x7fELF\x02\x01" + bytes(12) + pack("<H", 183 if arm else 62)
    settings = ("CGO_ENABLED=0", "-trimpath=true", f"GOOS={system}", f"GOARCH={arch}")
    data = header + b"".join(f"build\t{key}\n".encode() for key in settings)
    data += b"dep\texample.org/old\tv1.0.0\n=>\texample.org/new\tv1.2.3\th1:test\n"
    files = {name: (verify.ROOT / name).read_bytes().replace(b"\r\n", b"\n")
             for name in ("LICENSE", "README.md")}
    files["tfck.exe" if system == "windows" else "tfck"] = data
    license_text = (verify.ROOT / "internal/builtin/flate125/LICENSE").read_bytes().replace(b"\r\n", b"\n")
    files[verify.NOTICES] = (b"Go standard library and runtime (go1.27.5)\n" + license_text +
                            b"\nexample.org/new v1.2.3\n\n--- LICENSE ---\nexample\n--- LICENSE.libyaml ---\nexample\n")
    return files


class TestArchives(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dist = Path(tmp.name).resolve()
        self.sums = {}

    def write(self, target, files, mode=0o755):
        path = self.dist / verify.TARGETS[target]
        if path.suffix == ".zip":
            with zipfile.ZipFile(path, "w") as archive:
                for name, data in files.items():
                    info = zipfile.ZipInfo(name, (2000, 1, 1, 0, 0, 0))
                    info.create_system = 3
                    info.external_attr = (0o100000 | (mode if name == "tfck.exe" else 0o644)) << 16
                    archive.writestr(info, data)
        else:
            with tarfile.open(path, "w:gz") as archive:
                for name, data in files.items():
                    info = tarfile.TarInfo("./" + name)
                    info.size, info.mtime = len(data), 946684800
                    info.mode = mode if name == "tfck" else 0o644
                    archive.addfile(info, BytesIO(data))
        self.sums[path.name] = sha256(path.read_bytes()).hexdigest()
        manifest = "".join(f"{digest}  {name}\n" for name, digest in self.sums.items())
        (self.dist / "SHA256SUMS").write_text(manifest, encoding="ascii")
        return path

    def check(self, *targets):
        args = ["verify", "--dist", str(self.dist), *targets]
        with patch.object(sys, "argv", args), redirect_stdout(StringIO()) as out:
            verify.main()
        return out.getvalue().splitlines()

    def test_full_matrix_and_native_subset(self):
        for target in verify.TARGETS:
            self.write(target, fixture(target))
        self.assertEqual(len(self.check()), 6)
        self.assertEqual(self.check("windows/arm64"), ["Verified windows/arm64"])

    def test_windows_subset_with_crlf_checkout(self):
        target = "windows/amd64"
        self.write(target, fixture(target))
        checkout = self.dist / "source tree"
        for name in ("README.md", "LICENSE", "internal/builtin/flate125/LICENSE"):
            dest = checkout / name
            dest.parent.mkdir(parents=True, exist_ok=True)
            src = (verify.ROOT / name).read_bytes().replace(b"\r\n", b"\n")
            dest.write_bytes(src.replace(b"\n", b"\r\n"))
        with patch.object(verify, "ROOT", checkout):
            self.assertEqual(self.check(target), ["Verified windows/amd64"])

    def test_header_and_permissions(self):
        for system in ("linux", "darwin", "windows"):
            target = system + "/amd64"
            self.write(target, fixture(system + "/arm64"))
            with self.assertRaisesRegex(SystemExit, "header"):
                self.check(target)
            self.write(target, fixture(target), mode=0o777)
            with self.assertRaisesRegex(SystemExit, "mode"):
                self.check(target)

    def test_reject_modified_payloads_even_after_rehashing(self):
        target = "linux/amd64"
        files = fixture(target)
        for name, data, message in (
            ("tfck", files["tfck"] + str(self.dist).encode(), "Build directory"),
            ("tfck", files["tfck"].replace(b"GOOS=linux", b"GOOS=wrong"), "Go build"),
            ("LICENSE", b"", "empty"), ("README.md", b"modified", "Document"),
            ("extra", b"unexpected", "member"),
            (verify.NOTICES, files[verify.NOTICES].replace(b"v1.2.3", b"v1.0.0"), "dependency"),
        ):
            with self.subTest(message=message):
                self.write(target, {**files, name: data})
                with self.assertRaisesRegex(SystemExit, message):
                    self.check(target)

    def test_checksum_and_duplicate_manifest_entries(self):
        target = "linux/amd64"
        self.write(target, fixture(target)).write_bytes(b"invalid")
        with self.assertRaisesRegex(SystemExit, "checksum"):
            self.check(target)
        manifest = self.dist / "SHA256SUMS"
        manifest.write_bytes(manifest.read_bytes() * 2)
        with self.assertRaisesRegex(SystemExit, "manifest"):
            self.check(target)


if __name__ == "__main__":
    unittest.main()
