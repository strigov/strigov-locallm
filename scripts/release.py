"""Build the portable release archives and SHA256SUMS with Go and Python 3.9+."""
import gzip
import hashlib
import io
import os
from pathlib import Path
import re
import struct
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
VERSION = (ROOT / "VERSION").read_text("ascii").strip()
if not re.fullmatch(r"\d+\.\d+\.\d+", VERSION):
    raise ValueError("expected major.minor.patch in VERSION")
DEST = ROOT / "bin" / "release" / f"v{VERSION}"
TARGETS = [("windows", "amd64"), ("darwin", "arm64"), ("darwin", "amd64")]


def build(out, system, arch, cmd, gui=False):
    filename = cmd + (".exe" if system == "windows" else "")
    path = out / filename
    flags = ("-H=windowsgui " if gui else "") + "-s -w"
    if cmd == "locallm-host":
        flags += f" -X main.version={VERSION}"
    env = dict(os.environ, CGO_ENABLED="0", GOOS=system, GOARCH=arch)
    subprocess.run(["go", "build", "-trimpath", "-ldflags", flags, "-o", path,
                    "./cmd/" + cmd], env=env, cwd=ROOT, check=True)
    data = path.read_bytes()
    if system == "windows":
        offset, = struct.unpack_from("<I", data, 0x3C)
        valid = data[:2] == b"MZ" and data[offset:offset + 6] == b"PE\0\0\x64\x86"
    else:
        valid = struct.unpack_from("<II", data) == (
            0xFEEDFACF, {"amd64": 0x1000007, "arm64": 0x100000C}[arch])
    if not valid:
        raise ValueError(f"unexpected binary format: {path}")
    return filename, data


def notices(windows):
    modules = ["golang.org/x/sys", "gopkg.in/yaml.v3"]
    if windows:
        modules.append("fyne.io/systray")
    goroot = subprocess.check_output(["go", "env", "GOROOT"], cwd=ROOT, text=True).strip()
    result = [b"Go\n", (Path(goroot) / "LICENSE").read_bytes()]
    if windows:
        result.extend([b"Fluent UI Emoji", (ROOT / "internal/tray/assets/LICENSE-fluentui-emoji.txt").read_bytes()])
    for mod in modules:
        directory = subprocess.check_output(["go", "list", "-m", "-f", "{{.Dir}}", mod],
                                            cwd=ROOT, text=True).strip()
        result.extend([mod.encode(), (Path(directory) / "LICENSE").read_bytes()])
        notice = Path(directory) / "NOTICE"
        if notice.is_file():
            result.append(notice.read_bytes())
    return b"\n\n".join(result)


def package(out, system, arch):
    windows = system == "windows"
    prefix = f"locallm-v{VERSION}-{'windows' if windows else 'macos'}-{arch}"
    print("Building", prefix, flush=True)
    files = dict([build(out, system, arch, "locallm-host", gui=windows),
                  build(out, system, arch, "ggufinfo")])
    if windows:
        files["Start.cmd"] = b'@echo off\r\nstart "" "%~dp0locallm-host.exe" --init\r\n'
    else:
        files["Start.command"] = (b'#!/bin/sh\nset -eu\numask 077\n'
                                  b'cd "$(dirname "$0")"\nexec ./locallm-host --init "$@"\n')
    files["LICENSE"] = (ROOT / "LICENSE").read_bytes()
    files["README.md"] = (ROOT / "docs" / "portable.md").read_bytes()
    files["THIRD-PARTY.txt"] = notices(windows)
    archive = DEST / (prefix + (".zip" if windows else ".tar.gz"))
    if windows:
        with zipfile.ZipFile(archive, "w") as z:
            for name, data in files.items():
                z.writestr(zipfile.ZipInfo(f"{prefix}/{name}"), data, zipfile.ZIP_DEFLATED)
    else:
        with gzip.GzipFile(archive, "wb", mtime=0) as gz, tarfile.open(fileobj=gz, mode="w") as tar:
            for name, data in files.items():
                info = tarfile.TarInfo(f"{prefix}/{name}")
                info.mode = 0o755 if name in ("Start.command", "locallm-host", "ggufinfo") else 0o644
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
    return archive


def main():
    DEST.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as out:
        files = [package(Path(out), *target) for target in TARGETS]
    lines = [f"{hashlib.sha256(f.read_bytes()).hexdigest()}  {f.name}\n" for f in sorted(files)]
    (DEST / "SHA256SUMS").write_bytes("".join(lines).encode("ascii"))
    print(DEST)
    print("".join(lines), end="")


if __name__ == "__main__":
    main()
