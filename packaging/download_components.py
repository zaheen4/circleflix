#!/usr/bin/env python3
"""Fetch and stage the pinned components (aria2c, mpv, ffmpeg, licenses).

Reads ``components.lock.json`` beside this file. Downloads go to
``packaging/.cache-components/`` (gitignored) and are verified against the
recorded SHA256 on every run — a mismatched cache file is deleted and
re-downloaded, a mismatch after download aborts. Extracted runtime files
land in ``packaging/staging/``:

- ``staging/aria2c/aria2c.exe`` (plus its license texts in staging/licenses)
- ``staging/mpv/`` (mpv.exe, mpv.com, d3dcompiler_43.dll, fonts.conf —
  the directory the Inno setup copies beside the exe, and the sibling
  ``mpv/`` folder player discovery probes when frozen)
- ``staging/ffmpeg/`` (ffmpeg.exe + ffprobe.exe for Windows builds) and
  ``staging/ffmpeg-linux/`` (the Linux pair for portable builds) — the
  ``ffmpeg/`` folder beside the exe that built-in-player tool
  resolution probes when frozen
- ``staging/licenses/`` with a ``NOTICE.txt`` index mapping each file to
  its component and source URL.

Stdlib only, except 7z extraction which shells out to a system 7-Zip
(``7z``/``7za`` on PATH, or the standard Windows install location).
"""

import hashlib
import json
import shutil
import subprocess
import sys
import tarfile
import urllib.request
import zipfile
from collections.abc import Iterable
from pathlib import Path

HERE = Path(__file__).resolve().parent
MANIFEST_PATH = HERE / "components.lock.json"
CACHE_DIR = HERE / ".cache-components"
STAGING_DIR = HERE / "staging"
DOWNLOAD_TIMEOUT_SECONDS = 300


def sha256_of(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def fetch_verified(url: str, dest: Path, expected_sha256: str) -> Path:
    """Return dest if its hash matches; otherwise (re)download and verify."""
    if dest.is_file() and sha256_of(dest) == expected_sha256:
        print(f"cache hit (verified): {dest.name}")
        return dest
    if dest.is_file():
        print(f"cache hash mismatch, re-downloading: {dest.name}")
        dest.unlink()
    dest.parent.mkdir(parents=True, exist_ok=True)
    tmp = dest.with_name(dest.name + ".download")
    print(f"downloading {url}")
    request = urllib.request.Request(
        url, headers={"User-Agent": "CircleFlix-packaging"}
    )
    with (
        urllib.request.urlopen(request, timeout=DOWNLOAD_TIMEOUT_SECONDS) as response,
        tmp.open("wb") as out,
    ):
        shutil.copyfileobj(response, out, length=1024 * 1024)
    actual = sha256_of(tmp)
    if actual != expected_sha256:
        tmp.unlink(missing_ok=True)
        raise SystemExit(
            f"SHA256 mismatch for {dest.name}: expected {expected_sha256}, got {actual}; refusing to stage"
        )
    tmp.replace(dest)
    print(f"downloaded and verified: {dest.name} ({dest.stat().st_size} bytes)")
    return dest


def fetch_text_verified(url: str, dest: Path, expected_sha256: str) -> Path:
    """Download a license text and verify its SHA256 before writing.

    Fail-closed like the archive path: a missing pin in the manifest or a
    hash mismatch aborts without staging anything."""
    if not expected_sha256:
        raise SystemExit(
            f"license text {dest.name} has no sha256 pin in components.lock.json; refusing to fetch"
        )
    dest.parent.mkdir(parents=True, exist_ok=True)
    request = urllib.request.Request(
        url, headers={"User-Agent": "CircleFlix-packaging"}
    )
    with urllib.request.urlopen(request, timeout=DOWNLOAD_TIMEOUT_SECONDS) as response:
        data = response.read()
    if not data.strip():
        raise SystemExit(f"empty license text downloaded from {url}")
    actual = hashlib.sha256(data).hexdigest()
    if actual != expected_sha256:
        raise SystemExit(
            f"SHA256 mismatch for license text {dest.name}: expected {expected_sha256}, got {actual}; refusing to stage"
        )
    dest.write_bytes(data)
    print(f"fetched and verified license text: {dest.name} ({len(data)} bytes)")
    return dest


def find_7z() -> str:
    found = shutil.which("7z") or shutil.which("7za")
    if found:
        return found
    windows_default = Path(r"C:\Program Files\7-Zip\7z.exe")
    if windows_default.is_file():
        return str(windows_default)
    raise SystemExit(
        "7-Zip not found (looked for 7z/7za on PATH and "
        r"C:\Program Files\7-Zip\7z.exe); install p7zip/7-Zip to extract the mpv archive"
    )


def stage_aria2(archive: Path, manifest: dict) -> list[Path]:
    binary_name = manifest["archive_members"]["binary"]
    license_names = manifest["archive_members"]["licenses"]
    dest_binary_dir = STAGING_DIR / "aria2c"
    dest_licenses = STAGING_DIR / "licenses"
    dest_binary_dir.mkdir(parents=True, exist_ok=True)
    dest_licenses.mkdir(parents=True, exist_ok=True)
    staged: list[Path] = []
    with zipfile.ZipFile(archive) as zf:
        by_suffix = {}
        for member in zf.namelist():
            by_suffix[Path(member).name] = member
        for wanted in [binary_name, *license_names]:
            member = by_suffix.get(wanted)
            if member is None:
                raise SystemExit(f"{archive.name}: member {wanted} not found")
            data = zf.read(member)
            if wanted == binary_name:
                dest = dest_binary_dir / wanted
            else:
                dest = dest_licenses / f"aria2-{wanted}"
            dest.write_bytes(data)
            staged.append(dest)
            print(f"staged {dest.relative_to(STAGING_DIR)} ({len(data)} bytes)")
    return staged


def stage_mpv(archive: Path, manifest: dict) -> list[Path]:
    seven_z = find_7z()
    extract_dir = STAGING_DIR / ".mpv-extract"
    if extract_dir.exists():
        shutil.rmtree(extract_dir)
    extract_dir.mkdir(parents=True, exist_ok=True)
    print(f"extracting {archive.name} with {seven_z}")
    subprocess.run(
        [seven_z, "x", "-y", f"-o{extract_dir}", str(archive)],
        check=True,
        stdout=subprocess.DEVNULL,
    )
    dest_dir = STAGING_DIR / "mpv"
    dest_dir.mkdir(parents=True, exist_ok=True)
    staged: list[Path] = []
    for relative in manifest["runtime_files"]:
        source = extract_dir / relative
        if not source.is_file():
            raise SystemExit(
                f"{archive.name}: runtime file {relative} not found after extraction"
            )
        dest = dest_dir / Path(relative).name
        shutil.copy2(source, dest)
        staged.append(dest)
        print(f"staged {dest.relative_to(STAGING_DIR)} ({dest.stat().st_size} bytes)")
    shutil.rmtree(extract_dir)
    return staged


def _relative_member_map(named_contents: Iterable[tuple[str, bytes]]) -> dict[str, bytes]:
    """Map archive members by path relative to their top-level folder
    (e.g. ``bin/ffmpeg.exe``), rejecting duplicate relative paths with
    differing content instead of silently taking the last one."""
    members: dict[str, bytes] = {}
    for name, data in named_contents:
        parts = Path(name).parts
        relative = "/".join(parts[1:]) if len(parts) > 1 else name
        if relative in members and members[relative] != data:
            raise SystemExit(f"ffmpeg archive: duplicate member {relative}")
        members[relative] = data
    return members


def _stage_ffmpeg_members(
    members: dict[str, bytes], manifest: dict, dest_name: str
) -> tuple[list[Path], Path]:
    """Write ffmpeg/ffprobe binaries + the GPLv3 license text.

    ``members`` maps archive-relative paths to content (see
    ``_relative_member_map``); manifest ``runtime_files`` entries are
    matched by their full relative path, not basename. Binaries land
    in ``staging/<dest_name>/``; the license lands in staging/licenses
    under its ffmpeg-binary dest name (shared by both platform
    archives, which carry the identical GPLv3 text).
    """
    dest_binary_dir = STAGING_DIR / dest_name
    dest_licenses = STAGING_DIR / "licenses"
    dest_binary_dir.mkdir(parents=True, exist_ok=True)
    dest_licenses.mkdir(parents=True, exist_ok=True)
    staged: list[Path] = []
    license_dest: Path | None = None
    for relative in manifest["runtime_files"]:
        wanted = Path(relative).name
        data = members.get(relative)
        if data is None:
            raise SystemExit(f"ffmpeg archive: member {relative} not found")
        dest = dest_binary_dir / wanted
        dest.write_bytes(data)
        if not wanted.endswith(".exe"):
            dest.chmod(0o755)  # Linux binaries must be executable
        staged.append(dest)
        print(f"staged {dest.relative_to(STAGING_DIR)} ({len(data)} bytes)")
    license_name = manifest["license_file"]
    license_data = members.get(license_name)
    if license_data is None:
        raise SystemExit(f"ffmpeg archive: member {license_name} not found")
    license_dest = dest_licenses / "ffmpeg-binary-LICENSE.txt"
    license_dest.write_bytes(license_data)
    print(
        f"staged {license_dest.relative_to(STAGING_DIR)} ({len(license_data)} bytes)"
    )
    return staged, license_dest


def stage_ffmpeg(archive: Path, manifest: dict) -> tuple[list[Path], Path]:
    with zipfile.ZipFile(archive) as zf:
        named = [
            (member, zf.read(member))
            for member in zf.namelist()
            if not member.endswith("/")
        ]
    return _stage_ffmpeg_members(_relative_member_map(named), manifest, "ffmpeg")


def stage_ffmpeg_linux(archive: Path, manifest: dict) -> tuple[list[Path], Path]:
    named: list[tuple[str, bytes]] = []
    with tarfile.open(archive, "r:xz") as tf:
        for member in tf.getmembers():
            if not member.isfile():
                continue
            extracted = tf.extractfile(member)
            if extracted is not None:
                named.append((member.name, extracted.read()))
    return _stage_ffmpeg_members(_relative_member_map(named), manifest, "ffmpeg-linux")


def stage_licenses(manifest: dict) -> list[tuple[Path, str, str]]:
    dest_dir = STAGING_DIR / "licenses"
    dest_dir.mkdir(parents=True, exist_ok=True)
    indexed: list[tuple[Path, str, str]] = []
    for entry in manifest["license_texts"]:
        dest = fetch_text_verified(
            entry["url"], dest_dir / entry["dest"], entry.get("sha256", "")
        )
        indexed.append((dest, entry["component"], entry["url"]))
    return indexed


def write_notice_index(
    indexed: list[tuple[Path, str, str]],
    aria2_entries: list[Path],
    ffmpeg_license: Path | None = None,
) -> Path:
    lines = [
        "Third-party component licenses staged by download_components.py.",
        "Each file below maps to its component and the exact source it was",
        "fetched from (pinned in packaging/components.lock.json).",
        "",
    ]
    for dest in sorted(aria2_entries, key=lambda p: p.name):
        if dest.name == "aria2c.exe":
            continue
        lines.append(
            f"{dest.name}\taria2\t(from the pinned aria2 archive in components.lock.json)"
        )
    if ffmpeg_license is not None:
        lines.append(
            f"{ffmpeg_license.name}\tffmpeg-binary\t(from the pinned FFmpeg-Builds archive in components.lock.json; GPLv3 build, sources: https://ffmpeg.org)"
        )
    for dest, component, url in indexed:
        lines.append(f"{dest.name}\t{component}\t{url}")
    notice = STAGING_DIR / "licenses" / "NOTICE.txt"
    notice.write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(f"wrote {notice.relative_to(STAGING_DIR)}")
    return notice


def main() -> int:
    manifest = json.loads(MANIFEST_PATH.read_text(encoding="utf-8"))
    aria2 = manifest["aria2"]
    mpv = manifest["mpv"]
    ffmpeg = manifest["ffmpeg"]
    ffmpeg_linux = manifest["ffmpeg_linux"]

    aria2_archive = fetch_verified(
        aria2["url"], CACHE_DIR / aria2["file"], aria2["sha256"]
    )
    mpv_archive = fetch_verified(mpv["url"], CACHE_DIR / mpv["file"], mpv["sha256"])
    ffmpeg_archive = fetch_verified(
        ffmpeg["url"], CACHE_DIR / ffmpeg["file"], ffmpeg["sha256"]
    )
    ffmpeg_linux_archive = fetch_verified(
        ffmpeg_linux["url"], CACHE_DIR / ffmpeg_linux["file"], ffmpeg_linux["sha256"]
    )

    # Deterministic staging: clear previously staged component dirs.
    for stale in (
        STAGING_DIR / "aria2c",
        STAGING_DIR / "mpv",
        STAGING_DIR / "ffmpeg",
        STAGING_DIR / "ffmpeg-linux",
        STAGING_DIR / "licenses",
    ):
        if stale.exists():
            shutil.rmtree(stale)

    aria2_staged = stage_aria2(aria2_archive, aria2)
    stage_mpv(mpv_archive, mpv)
    _ffmpeg_staged, ffmpeg_license = stage_ffmpeg(ffmpeg_archive, ffmpeg)
    _ffmpeg_linux_staged, _ffmpeg_linux_license = stage_ffmpeg_linux(
        ffmpeg_linux_archive, ffmpeg_linux
    )
    indexed = stage_licenses(manifest)
    write_notice_index(indexed, aria2_staged, ffmpeg_license)
    print("components staged under packaging/staging/")
    return 0


if __name__ == "__main__":
    sys.exit(main())
