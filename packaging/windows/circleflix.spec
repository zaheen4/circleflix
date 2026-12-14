# PyInstaller onedir build for the CircleFlix frozen shell.
#
# Entry point: packaging/windows/circleflix_app.py (also runnable unfrozen).
# Build prerequisites (fail loudly below when missing):
#   1. Frontend staged into backend/app/_static (packaging/build-wheel.sh
#      builds the frontend and copies it there; a missing _static would
#      ship an empty UI, so this spec refuses to build without it).
#   2. Third-party components staged by packaging/download_components.py
#      (packaging/staging/licenses for the datas below; the aria2c binary
#      is copied beside the exe after COLLECT — datas land in _internal/,
#      but player/download discovery expects aria2c next to the exe).
#
# Bundled mpv is deliberately NOT part of this build: the installer ships
# packaging/staging/mpv as a sibling mpv\ directory beside the exe (player
# discovery probes <exe_dir>/mpv/mpv.exe when frozen), and the portable
# zip builder copies it the same way. See packaging/windows/circleflix.iss
# and packaging/windows/build-portable.sh.

import os
import shutil
import sys
from pathlib import Path

from PyInstaller.utils.hooks import collect_submodules

REPO_ROOT = Path(SPECPATH).resolve().parents[1]
IS_WINDOWS = sys.platform.startswith("win")
APP_NAME = "CircleFlix"

STATIC_DIR = REPO_ROOT / "backend" / "app" / "_static"
if not (STATIC_DIR / "index.html").is_file():
    raise SystemExit(
        f"frontend not staged: {STATIC_DIR / 'index.html'} is missing. "
        "Run packaging/build-wheel.sh first (it builds the frontend and "
        "copies frontend/dist to backend/app/_static)."
    )

LICENSES_DIR = REPO_ROOT / "packaging" / "staging" / "licenses"
if not (LICENSES_DIR / "NOTICE.txt").is_file():
    raise SystemExit(
        f"component licenses not staged: {LICENSES_DIR / 'NOTICE.txt'} is missing. "
        "Run packaging/download_components.py first."
    )

ARIA2_BINARY_NAME = "aria2c.exe" if IS_WINDOWS else "aria2c"
ARIA2_STAGED = REPO_ROOT / "packaging" / "staging" / "aria2c" / ARIA2_BINARY_NAME
if IS_WINDOWS and not ARIA2_STAGED.is_file():
    raise SystemExit(
        f"aria2c not staged: {ARIA2_STAGED} is missing. "
        "Run packaging/download_components.py first."
    )

ICON_PATH = REPO_ROOT / "packaging" / "assets" / "circleflix.ico"
VERSION_FILE = REPO_ROOT / "packaging" / "windows" / "version_info.txt"

# uvicorn selects loop/protocol/lifespan implementations dynamically;
# plyer selects backends dynamically at import. Collect their submodules
# wholesale. pystray is collected only on Windows: the tray is
# Windows-only, and collecting it on a headless Linux builder makes
# pystray probe X11 (DisplayNameError noise, no benefit). winreg is a
# stdlib extension module imported by name inside playback discovery —
# PyInstaller's analysis sees that import on Windows directly, no
# hidden import entry is needed (listed explicitly on win32 only as a
# guard).
hiddenimports = collect_submodules("uvicorn") + collect_submodules("plyer")
if IS_WINDOWS:
    hiddenimports += collect_submodules("pystray") + ["winreg"]

datas = [
    (str(STATIC_DIR), "app/_static"),
    (str(LICENSES_DIR), "licenses"),
    (str(REPO_ROOT / "packaging" / "assets" / "circleflix.png"), "assets"),
]

a = Analysis(
    [str(REPO_ROOT / "packaging" / "windows" / "circleflix_app.py")],
    pathex=[str(REPO_ROOT / "backend")],
    binaries=[],
    datas=datas,
    hiddenimports=hiddenimports,
    hookspath=[],
    hooksconfig={},
    runtime_hooks=[],
    excludes=[],
    noarchive=False,
)

pyz = PYZ(a.pure)

exe_kwargs = {
    "name": APP_NAME,
    "debug": False,
    "bootloader_ignore_signals": False,
    "strip": False,
    "upx": False,
    "console": False,
    "disable_windowed_traceback": False,
}
if IS_WINDOWS:
    exe_kwargs["icon"] = str(ICON_PATH)
    exe_kwargs["version"] = str(VERSION_FILE)

exe = EXE(
    pyz,
    a.scripts,
    [],
    exclude_binaries=True,
    **exe_kwargs,
)

coll = COLLECT(
    exe,
    a.binaries,
    a.datas,
    strip=False,
    upx=False,
    upx_exclude=[],
    name=APP_NAME,
)

# Post-collect: place aria2c beside the exe in the onedir root (discovery
# and the worker spawn it by name/path from the exe directory, not from
# _internal where datas would put it).
if ARIA2_STAGED.is_file():
    bundle_dir = Path.cwd() / "dist" / APP_NAME
    target = bundle_dir / ARIA2_BINARY_NAME
    bundle_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy2(ARIA2_STAGED, target)
    print(f"copied aria2c beside exe: {target}")
elif IS_WINDOWS:
    raise SystemExit(f"aria2c staging vanished before copy: {ARIA2_STAGED}")
else:
    print(
        "warning: no staged aria2c for this platform "
        f"({ARIA2_STAGED}); onedir will rely on a system aria2c"
    )
