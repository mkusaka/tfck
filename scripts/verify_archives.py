"""Check release contents without extracting or running the candidate."""
import argparse
from hashlib import sha256
import os
from pathlib import Path
import re
import stat
from struct import unpack_from, error as StructError
import tarfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
NOTICES = "THIRD_PARTY_NOTICES.txt"
TARGETS = {f"{system}/{arch}": f"tfck-{system}-{arch}." + ("zip" if system == "windows" else "tar.gz")
           for system in ("linux", "darwin", "windows") for arch in ("amd64", "arm64")}


def require(ok, reason):
    if not ok:
        raise SystemExit(reason)


def contents(path, exe):
    expected = {exe, "LICENSE", "README.md", NOTICES}
    files = {}
    if path.suffix == ".zip":
        with zipfile.ZipFile(path) as archive:
            for info in archive.infolist():
                name = info.filename
                require(name in expected and name not in files, "Unexpected ZIP member")
                mode = info.external_attr >> 16
                if info.create_system == 3:
                    allowed = (0o644, 0o755) if name == exe else (0o644,)
                    require(stat.S_ISREG(mode) and stat.S_IMODE(mode) in allowed, "Invalid ZIP mode")
                require(info.date_time == (2000, 1, 1, 0, 0, 0), "Unexpected ZIP timestamp")
                files[name] = archive.read(info)
    else:
        with tarfile.open(path, "r:gz") as archive:
            for info in archive:
                require(info.uid == info.gid == 0 and info.mtime == 946684800, "Invalid tar metadata")
                if info.name == "." and info.isdir():
                    continue
                name = info.name.removeprefix("./")
                require(info.isfile() and name in expected and name not in files, "Unexpected tar member")
                require(info.mode == (0o755 if name == exe else 0o644), "Invalid tar mode")
                files[name] = archive.extractfile(info).read()
    require(files.keys() == expected and all(files.values()), "Missing or empty archive member")
    return files


def check_binary(data, system, arch):
    arm = arch == "arm64"
    if system == "linux":
        valid = data.startswith(b"\x7fELF\x02\x01") and unpack_from("<H", data, 18)[0] == (183 if arm else 62)
    elif system == "darwin":
        magic, cpu, _, kind = unpack_from("<IIII", data)
        valid = magic == 0xFEEDFACF and cpu == (0x100000C if arm else 0x1000007) and kind == 2
    else:
        offset = unpack_from("<I", data, 60)[0]
        magic, machine = unpack_from("<4sH", data, offset)
        valid = data.startswith(b"MZ") and magic == b"PE\0\0" and machine == (0xAA64 if arm else 0x8664)
    require(valid, "Unexpected executable header")
    for setting in (f"GOOS={system}", f"GOARCH={arch}", "-trimpath=true", "CGO_ENABLED=0"):
        require(f"build\t{setting}\n".encode() in data, "Unexpected Go build settings")


def check_notices(data, notices):
    require(notices.startswith(b"Go standard library and runtime (go") and
            b"--- LICENSE.libyaml ---" in notices and
            (ROOT / "internal/builtin/flate125/LICENSE").read_bytes().replace(b"\r\n", b"\n") in notices,
            "Missing runtime or secondary license")
    # Replaced dependencies carry the checksum on the replacement line.
    modules = set(re.findall(rb"\n(?:dep|=>)\t(\S+)\t(v\S+)\th1:", data))
    require(modules, "Missing dependency build metadata")
    for module, version in modules:
        header = b"\n" + module + b" " + version + b"\n\n--- "
        require(any(header + label in notices for label in (b"LICENSE", b"LICENCE", b"COPYING")),
                "Missing dependency notice")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dist", type=Path, default=ROOT / "dist")
    parser.add_argument("targets", nargs="*", metavar="OS/ARCH")
    args = parser.parse_args()
    selected = args.targets or list(TARGETS)
    require(set(selected) <= TARGETS.keys(), "Unknown target")
    sums = {}
    for line in (args.dist / "SHA256SUMS").read_text(encoding="ascii").splitlines():
        digest, _, name = line.partition("  ")
        require(name in TARGETS.values() and name not in sums and re.fullmatch("[a-f0-9]{64}", digest),
                "Invalid checksum manifest")
        sums[name] = digest
    roots = {ROOT, args.dist.resolve()}
    for key in ("GITHUB_WORKSPACE", "RUNNER_TEMP", "GOCACHE", "GOPATH", "GOROOT", "TMPDIR"):
        if os.environ.get(key):
            roots.add(Path(os.environ[key]).resolve())
    markers = {text.encode() for path in roots if len(path.parts) > 2 for text in (str(path), path.as_posix())}
    previous = None
    for target in selected:
        system, arch = target.split("/")
        path = args.dist / TARGETS[target]
        require(sha256(path.read_bytes()).hexdigest() == sums.get(path.name), "Archive checksum mismatch")
        exe = "tfck.exe" if system == "windows" else "tfck"
        files = contents(path, exe)
        for name, data in files.items():
            require(not any(marker in data for marker in markers), "Build directory found in archive")
            if name in ("LICENSE", "README.md"):
                require(data == (ROOT / name).read_bytes().replace(b"\r\n", b"\n"), "Document mismatch")
        check_binary(files[exe], system, arch)
        check_notices(files[exe], files[NOTICES])
        require(previous is None or previous == files[NOTICES], "Notices differ across targets")
        previous = files[NOTICES]
        print("Verified", target)


if __name__ == "__main__":
    try:
        main()
    except (OSError, EOFError, UnicodeError, StructError, tarfile.TarError, zipfile.BadZipFile):
        raise SystemExit("Unreadable release metadata or archive") from None
