import hashlib
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from zipfile import ZipFile, ZIP_DEFLATED


source = Path(__file__).resolve().parent
repo = source.parents[1]
output = repo / "release/family-rc4"
notices = [repo / "LICENSE", repo / "THIRD_PARTY_NOTICES"]
client = [output / "customer/magpie.exe", source / "使用说明.txt"]
service = [output / "admin" / name for name in (
    "family-usage-linux-amd64", "family-usage-linux-arm64", "family-usage-windows-amd64.exe")]
service.extend(source / name for name in (
    "verify.py", "family-usage.service", "Caddyfile.example", "部署说明.md"))


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def package(label, files):
    archive = output / f"Magpie-Plus-Family-{label}-RC4.zip"
    entries = files + notices
    with ZipFile(archive, "w", ZIP_DEFLATED, compresslevel=5) as bundle:
        for path in entries:
            bundle.write(path, path.name)
    with tempfile.TemporaryDirectory() as temporary, ZipFile(archive) as bundle:
        if bundle.namelist() != [path.name for path in entries] or bundle.testzip():
            raise ValueError("Unexpected ZIP contents")
        bundle.extractall(temporary)
        root = Path(temporary)
        for path in entries:
            if digest(root / path.name) != digest(path):
                raise ValueError(path.name)
        if label == "Windows-x64":
            env = os.environ.copy()
            for key in ("HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_CACHE_HOME"):
                env[key] = temporary
            result = subprocess.run([root / "magpie.exe", "--version"], cwd=root, env=env,
                                    capture_output=True, timeout=30, check=True)
            if b"v0.1.5322-plus.family.rc4" not in result.stdout + result.stderr:
                raise ValueError("Wrong client version")
        else:
            subprocess.run([sys.executable, root / "verify.py"], cwd=root, timeout=60, check=True)
    print("PASS", archive.name, archive.stat().st_size, flush=True)
    return f"{digest(archive)}  {archive.name}\n"


if __name__ == "__main__":
    checks = package("Windows-x64", client)
    if "--include-server" in sys.argv[1:]:
        checks += package("Server", service)
    (output / "SHA256SUMS.txt").write_text(checks, encoding="ascii")
