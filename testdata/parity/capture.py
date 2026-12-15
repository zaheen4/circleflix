"""Phase-0 parity capture: regenerate every fixture in this directory.

Run (from the worktree root, no installs, no server ports):

    PYTHONPATH=<worktree>/backend \
    <main-checkout>/.venv/bin/python testdata/parity/capture.py

Outputs (all in this directory):
  openapi.json           FastAPI ``create_app(...).openapi()``, pretty-printed
  golden-endpoints.json  TestClient responses against a seeded tmp DB
  schema.sql             sqlite_master SQL from a fresh ``init_db``
  seed-rows.json         the seeded rows behind the goldens
  config-matrix.json     Settings precedence probes (subprocess-isolated)

Hermetic state lives under
``~/.cache/agent-tmp/opencode/go-phase0-qa/parity-run``
(override with ``PARITY_QA_DIR``) and is wiped at the start of each run.
Volatile values in the goldens (tmp paths, the media-file path, host disk
sizes, the app version) are replaced with documented placeholders; see
``NORMALIZATION`` in golden-endpoints.json and the Phase-0 spec report.
The fake TMDB key below exists only to prove ``/api/settings`` never echoes
a configured key; capture asserts it appears in no fixture.
"""

import json
import os
import shutil
import sqlite3
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

# --------------------------------------------------------------------------
# Hermetic environment must be in place BEFORE importing app.main: that
# module builds a module-level ``create_app()`` at import time, which
# resolves Settings() (config/state dirs, .env, settings.json) from env.
# Mirrors backend/tests/conftest.py::_isolate_config_state_dirs.
# --------------------------------------------------------------------------

OUT_DIR = Path(__file__).resolve().parent
QA_ROOT = Path(
    os.environ.get(
        "PARITY_QA_DIR",
        str(Path.home() / ".cache" / "agent-tmp" / "opencode" / "go-phase0-qa"),
    )
)
RUN_ROOT = QA_ROOT / "parity-run"
BACKEND_DIR = OUT_DIR.parents[1] / "backend"

# The requested spike clip; fallbacks are probed in order (the requested
# path was absent on the capture host -- see the spec report).
_CACHE = Path.home() / ".cache" / "agent-tmp" / "opencode"
MEDIA_CANDIDATES = [
    os.environ.get("PARITY_MEDIA_FILE", ""),
    str(_CACHE / "spike" / "clips" / "e_h264_aac_subs.mkv"),
    str(
        _CACHE
        / "builtin-player-frontend-smoke"
        / "lib"
        / "Movies"
        / "Spike Test (2026)"
        / "SpikeTest.S01E01.mkv"
    ),
]
MEDIA_FILE = next((p for p in MEDIA_CANDIDATES if p and Path(p).is_file()), None)

FAKE_TMDB_KEY = "parity-fake-tmdb-key-not-a-real-secret-0000000000"

CONFIG_DIR = RUN_ROOT / "config"
STATE_DIR = RUN_ROOT / "state"
LIBRARY_DIR = RUN_ROOT / "library"

os.environ["CIRCLEFLIX_CONFIG_DIR"] = str(CONFIG_DIR)
os.environ["CIRCLEFLIX_STATE_DIR"] = str(STATE_DIR)
os.environ["CIRCLEFLIX_NOTIFICATIONS"] = "0"
# Pin the remux-cache cap: without an override it is 5% of free disk
# (streaming.py _machine_default_stream_cache_max_bytes), which changes
# between runs. The env override itself is parity behavior worth fixing.
os.environ["CIRCLEFLIX_STREAM_CACHE_MAX_BYTES"] = "3221225472"
# A leaked real key must never reach the goldens.
os.environ.pop("CIRCLEFLIX_TMDB_API_KEY", None)
os.environ.pop("TMDB_API_KEY", None)

from fastapi.testclient import TestClient  # noqa: E402

from app.config import Settings  # noqa: E402
from app.db import get_session, get_session_factory, init_db, reset_engine  # noqa: E402
from app.main import create_app  # noqa: E402
from app.models import (  # noqa: E402
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Season,
    Source,
    Title,
    TitleKind,
)

TV_CREATED = datetime(2026, 1, 1, 12, 0, 0, tzinfo=timezone.utc)
MOVIE_CREATED = datetime(2026, 1, 3, 12, 0, 0, tzinfo=timezone.utc)
WATCHED_AT = datetime(2026, 1, 2, 12, 0, 0, tzinfo=timezone.utc)
JOB_CREATED = datetime(2026, 1, 4, 12, 0, 0, tzinfo=timezone.utc)


def _wipe_run_root() -> None:
    """Recreate the hermetic run root (guarded to the QA tree)."""
    assert RUN_ROOT.name == "parity-run" and ".cache" in str(RUN_ROOT), RUN_ROOT
    shutil.rmtree(RUN_ROOT, ignore_errors=True)
    for directory in (CONFIG_DIR, STATE_DIR, LIBRARY_DIR):
        directory.mkdir(parents=True, exist_ok=True)


def _golden_settings(db_name: str) -> Settings:
    return Settings(
        _env_file=None,
        db_path=RUN_ROOT / db_name,
        library_path=LIBRARY_DIR,
        state_dir=STATE_DIR,
        config_dir=CONFIG_DIR,
        port=18765,
        # "none" makes /api/settings' detected block host-independent
        # (playback.py:364-365); the fake key proves write-only handling.
        player="none",
        tmdb_api_key=FAKE_TMDB_KEY,
        update_check_enabled=False,
    )


def _seed(session) -> dict:
    """Seed: 1 TV title (2 episodes) + 1 movie, all with fixed timestamps."""
    assert MEDIA_FILE is not None, "no media file found; tried: " + ", ".join(
        p for p in MEDIA_CANDIDATES if p
    )
    media_size = Path(MEDIA_FILE).stat().st_size

    tv = Title(
        kind=TitleKind.TV,
        name="Parity Show",
        year=2026,
        synopsis="A parity-fixture television series.",
        genres=["Drama", "Sci-Fi"],
        rating=8.5,
        poster_relpath=None,
        backdrop_relpath=None,
        tvmaze_id=999001,
        tmdb_id=None,
        source_url="https://example.invalid/parity-show",
        auto_download_next=False,
        created_at=TV_CREATED,
    )
    session.add(tv)
    session.flush()
    session.add(Season(title_id=tv.id, number=1))
    session.add(
        Source(
            title_id=tv.id,
            base_url="https://example.invalid/parity-show/",
            host="example.invalid",
            quality="1080p",
            is_preferred=True,
        )
    )
    ep1 = Episode(
        title_id=tv.id,
        season_number=1,
        number=1,
        name="Pilot",
        airdate="2026-01-01",
        filename="Parity.Show.S01E01.1080p.mkv",
        file_url="https://example.invalid/parity-show/Parity.Show.S01E01.1080p.mkv",
        size_bytes=media_size,
        quality="1080p",
        host="example.invalid",
        status=EpisodeStatus.DOWNLOADED,
        watched_at=WATCHED_AT,
        progress_seconds=2700,
        runtime_seconds=3600,
        thumb_relpath=None,
    )
    ep2 = Episode(
        title_id=tv.id,
        season_number=1,
        number=2,
        name="Second",
        airdate="2026-01-08",
        filename="Parity.Show.S01E02.1080p.mkv",
        file_url="https://example.invalid/parity-show/Parity.Show.S01E02.1080p.mkv",
        size_bytes=media_size,
        quality="1080p",
        host="example.invalid",
        status=EpisodeStatus.AVAILABLE,
        watched_at=None,
        progress_seconds=0,
        runtime_seconds=3600,
        thumb_relpath=None,
    )
    session.add_all([ep1, ep2])
    session.flush()

    movie = Title(
        kind=TitleKind.MOVIE,
        name="Parity Movie",
        year=2025,
        synopsis="A parity-fixture film.",
        genres=["Comedy"],
        rating=7.25,
        poster_relpath=None,
        backdrop_relpath=None,
        tvmaze_id=None,
        tmdb_id=999002,
        source_url="https://example.invalid/parity-movie",
        auto_download_next=False,
        created_at=MOVIE_CREATED,
    )
    session.add(movie)
    session.flush()
    session.add(Season(title_id=movie.id, number=1))
    movie_ep = Episode(
        title_id=movie.id,
        season_number=1,
        number=1,
        name="Parity Movie",
        airdate="2025-06-01",
        filename="Parity.Movie.2025.1080p.mkv",
        file_url="https://example.invalid/parity-movie/Parity.Movie.2025.1080p.mkv",
        size_bytes=media_size,
        quality="1080p",
        host="example.invalid",
        status=EpisodeStatus.DOWNLOADED,
        watched_at=None,
        progress_seconds=0,
        runtime_seconds=5400,
        thumb_relpath=None,
    )
    session.add(movie_ep)
    session.flush()

    # dest_path points at the real (read-only) spike clip: the tracks
    # endpoint probes it with ffprobe; nothing remuxes or streams it.
    job1 = DownloadJob(
        episode_id=ep1.id,
        title_id=tv.id,
        url=ep1.file_url,
        dest_path=MEDIA_FILE,
        aria2_gid="parity-gid-ep1",
        status=DownloadJobStatus.COMPLETE,
        bytes_downloaded=media_size,
        total_bytes=media_size,
        download_speed_bps=0,
        error=None,
        priority=0,
        attempts=0,
        retry_at=None,
        created_at=JOB_CREATED,
        updated_at=JOB_CREATED,
    )
    job2 = DownloadJob(
        episode_id=movie_ep.id,
        title_id=movie.id,
        url=movie_ep.file_url,
        dest_path=MEDIA_FILE,
        aria2_gid="parity-gid-movie",
        status=DownloadJobStatus.COMPLETE,
        bytes_downloaded=media_size,
        total_bytes=media_size,
        download_speed_bps=0,
        error=None,
        priority=0,
        attempts=0,
        retry_at=None,
        created_at=JOB_CREATED,
        updated_at=JOB_CREATED,
    )
    session.add_all([job1, job2])
    session.commit()
    return {
        "tv_title_id": tv.id,
        "movie_title_id": movie.id,
        "tv_episode1_id": ep1.id,
        "tv_episode2_id": ep2.id,
        "movie_episode_id": movie_ep.id,
        "tv_job_id": job1.id,
        "movie_job_id": job2.id,
        "media_size_bytes": media_size,
    }


def _replace_paths(value, replacements: dict[str, str]):
    if isinstance(value, str):
        for old, new in replacements.items():
            value = value.replace(old, new)
        return value
    if isinstance(value, list):
        return [_replace_paths(item, replacements) for item in value]
    if isinstance(value, dict):
        return {k: _replace_paths(v, replacements) for k, v in value.items()}
    return value


def capture_openapi_and_goldens(ids: dict) -> dict:
    settings = _golden_settings("golden.db")
    init_db(settings)

    def override_get_session():
        session = get_session_factory()()
        try:
            yield session
        finally:
            session.close()

    app = create_app(settings)
    openapi = app.openapi()
    app.dependency_overrides[get_session] = override_get_session
    replacements = {str(RUN_ROOT): "<TMP>", MEDIA_FILE: "<MEDIA_FILE>"}
    cases = []

    def record(case_id, method, path, response):
        raw_text = response.text
        assert FAKE_TMDB_KEY not in raw_text, f"secret leak in {case_id}"
        try:
            body = response.json()
        except ValueError:
            body = {"_non_json_text_prefix": raw_text[:200]}
        body = _replace_paths(body, replacements)
        cases.append(
            {
                "id": case_id,
                "method": method,
                "path": path,
                "status": response.status_code,
                "body": body,
            }
        )
        return body

    try:
        with TestClient(app) as client:
            record("health", "GET", "/api/health", client.get("/api/health"))
            record("titles-list", "GET", "/api/titles", client.get("/api/titles"))
            record(
                "title-detail-tv",
                "GET",
                f"/api/titles/{ids['tv_title_id']}",
                client.get(f"/api/titles/{ids['tv_title_id']}"),
            )
            record(
                "title-detail-movie",
                "GET",
                f"/api/titles/{ids['movie_title_id']}",
                client.get(f"/api/titles/{ids['movie_title_id']}"),
            )
            record(
                "episode-detail-watched",
                "GET",
                f"/api/episodes/{ids['tv_episode1_id']}",
                client.get(f"/api/episodes/{ids['tv_episode1_id']}"),
            )
            stats = record(
                "library-stats",
                "GET",
                "/api/library/stats",
                client.get("/api/library/stats"),
            )
            record(
                "downloads-list", "GET", "/api/downloads", client.get("/api/downloads")
            )
            settings_body = record(
                "settings", "GET", "/api/settings", client.get("/api/settings")
            )
            record(
                "playback-tracks",
                "GET",
                f"/api/playback/{ids['tv_episode1_id']}/tracks",
                client.get(f"/api/playback/{ids['tv_episode1_id']}/tracks"),
            )
    finally:
        app.dependency_overrides.clear()
        reset_engine()

    # Volatile fields: host disk sizes and the installed-distribution
    # version cannot match between two runs/servers. The Phase-1 harness
    # must wildcard these keys (see spec report), not compare literally.
    stats["free_bytes"] = "<VOLATILE_FREE_BYTES>"
    stats["total_bytes"] = "<VOLATILE_TOTAL_BYTES>"
    settings_body["app_version"] = "<APP_VERSION>"
    settings_body["library_info"]["free_bytes"] = "<VOLATILE_FREE_BYTES>"
    assert settings_body["tmdb_configured"] is True

    golden = {
        "description": (
            "Golden responses from the Python app (TestClient, seeded tmp "
            "DB). Re-running capture.py must reproduce this file byte-for-"
            "byte after formatting (json indent=2, keys in insertion order)."
        ),
        "normalization": {
            "<TMP>": "hermetic run root (go-phase0-qa/parity-run)",
            "<MEDIA_FILE>": "absolute path of the probed spike media file",
            "<VOLATILE_FREE_BYTES>": "host free-disk bytes at capture time",
            "<VOLATILE_TOTAL_BYTES>": "host total-disk bytes at capture time",
            "<APP_VERSION>": "importlib.metadata version of `circleflix`",
        },
        "seed": {
            "tv_title_id": ids["tv_title_id"],
            "movie_title_id": ids["movie_title_id"],
            "tv_episode1_id": ids["tv_episode1_id"],
            "tv_episode2_id": ids["tv_episode2_id"],
            "movie_episode_id": ids["movie_episode_id"],
            "settings_port": 18765,
            "settings_player": "none (deterministic detected block)",
            "tmdb_configured": True,
            "tmdb_key_in_fixture": False,
            "stream_cache_max_bytes_env": 3221225472,
        },
        "cases": cases,
    }
    return openapi, golden


def capture_schema() -> str:
    settings = Settings(
        _env_file=None,
        db_path=RUN_ROOT / "schema.db",
        library_path=LIBRARY_DIR,
        state_dir=STATE_DIR,
        config_dir=CONFIG_DIR,
        update_check_enabled=False,
    )
    init_db(settings)
    reset_engine()
    conn = sqlite3.connect(str(RUN_ROOT / "schema.db"))
    try:
        # (type='index') sorts tables before indexes, then name: plain
        # name order breaks replay (an index precedes its table). Never
        # ORDER BY rowid: create_all emits indexes in hash-dependent
        # order, so creation order flips between processes/runs. The
        # object SQL text is the parity contract.
        rows = conn.execute(
            "SELECT type, name, tbl_name, sql FROM sqlite_master "
            "WHERE sql IS NOT NULL ORDER BY (type = 'index'), name"
        ).fetchall()
    finally:
        conn.close()
    lines = [
        "-- CircleFlix schema: sqlite_master SQL from a fresh init_db (tmp DB).",
        "-- Objects are ordered tables-then-indexes by name (creation/",
        "-- rowid order is hash-dependent in create_all and flips",
        "-- between runs; object SQL text is the parity contract).",
        "-- Auto-index rows (sql IS NULL)",
        "-- are omitted; UNIQUE constraints appear inline.",
        "",
    ]
    for _type, _name, _tbl, sql in rows:
        lines.append(sql.rstrip().rstrip(";") + ";")
        lines.append("")
    return "\n".join(lines).rstrip() + "\n"


def capture_seed_rows(ids: dict) -> dict:
    conn = sqlite3.connect(str(RUN_ROOT / "golden.db"))
    conn.row_factory = sqlite3.Row
    try:
        tables = {}
        for table in ("titles", "seasons", "episodes", "download_jobs", "sources"):
            rows = [
                dict(r)
                for r in conn.execute(f"SELECT * FROM {table} ORDER BY id").fetchall()
            ]
            tables[table] = rows
    finally:
        conn.close()
    tables = _replace_paths(
        tables, {str(RUN_ROOT): "<TMP>", MEDIA_FILE: "<MEDIA_FILE>"}
    )
    return {
        "description": (
            "Rows seeded into the golden DB (raw SQLite values; datetimes "
            "as stored). dest_path uses the <MEDIA_FILE> placeholder."
        ),
        "media_file": {
            "placeholder": "<MEDIA_FILE>",
            "basename": Path(MEDIA_FILE).name,
            "size_bytes": ids["media_size_bytes"],
            "requested_basename": Path(MEDIA_CANDIDATES[1]).name,
            "requested_path_existed": Path(MEDIA_CANDIDATES[1]).is_file(),
            "note": (
                "Requested spike clip is MEDIA_CANDIDATES[1] in capture.py; "
                "when absent the script falls back to MEDIA_CANDIDATES[2] "
                "(same h264/aac/subrip shape) or PARITY_MEDIA_FILE."
            ),
        },
        "ids": {k: v for k, v in ids.items() if k != "media_size_bytes"},
        "tables": tables,
    }


# --------------------------------------------------------------------------
# Config matrix: each case runs Settings() in a clean subprocess.
# --------------------------------------------------------------------------

_SETTINGS_PROBE = """
import json, os, sys
raw = os.environ.get("PARITY_INIT_JSON", "{}")
init = json.loads(raw)
import app.config as cfg
prefix = os.environ.get("PARITY_PROJECT_ROOT")
if prefix:
    cfg.PROJECT_ROOT = __import__("pathlib").Path(prefix)
if os.environ.get("PARITY_FROZEN") == "1":
    sys.frozen = True
from app.config import Settings
try:
    s = Settings(**init)
    out = {
        "library_path": str(s.library_path),
        "port": s.port,
        "player": s.player,
        "player_path": s.player_path,
        "config_dir": str(s.config_dir),
        "state_dir": str(s.state_dir),
        "db_path": str(s.db_path),
        "tmdb_configured": bool(s.tmdb_api_key),
    }
    print(json.dumps({"ok": True, "settings": out}))
except Exception as exc:
    print(json.dumps({"ok": False, "error_type": type(exc).__name__,
                      "error": str(exc)[:300]}))
"""

_RESOLVE_PROBE = """
import json, os
from pathlib import Path
from app.config import resolve_config_dir, resolve_state_dir
base = Path(os.environ["PARITY_PORTABLE_BASE"])
env = dict(os.environ)
win_env = {"PATH": env.get("PATH", "")}
print(json.dumps({
    "config_dir": str(resolve_config_dir(env, portable_base=base)),
    "state_dir": str(resolve_state_dir(env, portable_base=base)),
    "windows_defaults": {
        "config_dir": str(resolve_config_dir(
            win_env, home=base / "winhome", platform_name="win32",
            portable_base=base / "nonexistent")),
        "state_dir": str(resolve_state_dir(
            win_env, home=base / "winhome", platform_name="win32",
            portable_base=base / "nonexistent")),
    },
}))
"""


def _probe_case(
    case_root: Path,
    *,
    env_extra=None,
    files=None,
    init=None,
    probe="settings",
    project_root=None,
    frozen=False,
):
    """Run one Settings probe in a subprocess with a scrubbed environment."""
    case_root.mkdir(parents=True, exist_ok=True)
    (case_root / "home").mkdir(parents=True, exist_ok=True)
    config_dir = case_root / "config"
    state_dir = case_root / "state"
    config_dir.mkdir(parents=True, exist_ok=True)
    state_dir.mkdir(parents=True, exist_ok=True)
    for rel, content in (files or {}).items():
        target = case_root / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")
    env = {
        "PATH": os.environ.get("PATH", ""),
        "HOME": str(case_root / "home"),
        "PYTHONPATH": str(BACKEND_DIR),
        "PYTHONDONTWRITEBYTECODE": "1",
        "CIRCLEFLIX_CONFIG_DIR": str(config_dir),
        "CIRCLEFLIX_STATE_DIR": str(state_dir),
    }
    if probe == "resolve":
        env.pop("CIRCLEFLIX_CONFIG_DIR")
        env.pop("CIRCLEFLIX_STATE_DIR")
    env.update(env_extra or {})
    if probe == "settings" and init:
        env["PARITY_INIT_JSON"] = json.dumps(init)
    if project_root is not None:
        env["PARITY_PROJECT_ROOT"] = str(project_root)
    if frozen:
        env["PARITY_FROZEN"] = "1"
    if probe == "resolve":
        env["PARITY_PORTABLE_BASE"] = str(case_root / "base")
    code = _SETTINGS_PROBE if probe == "settings" else _RESOLVE_PROBE
    proc = subprocess.run(
        [sys.executable, "-c", code],
        env=env,
        cwd=str(case_root),
        capture_output=True,
        text=True,
        timeout=60,
    )
    if proc.returncode != 0:
        raise RuntimeError(f"probe failed for {case_root}: {proc.stderr[-2000:]}")
    result = json.loads(proc.stdout.strip().splitlines()[-1])
    return _replace_paths(result, {str(case_root): "<CASE_TMP>"})


def _cfg_case(case_root, **kwargs):
    """_probe_case with the case's own config/state dirs pre-created."""
    return _probe_case(case_root, **kwargs)


def capture_config_matrix() -> dict:
    base = RUN_ROOT / "config-cases"
    base.mkdir(parents=True, exist_ok=True)
    cases = []

    def add(case_id, description, source_lines, inputs, result, notes=None):
        cases.append(
            {
                "id": case_id,
                "description": description,
                "source_lines": source_lines,
                "inputs": inputs,
                "probed": True,
                "result": result,
                **({"notes": notes} if notes else {}),
            }
        )

    cfg = "backend/app/config.py"

    # 1. Defaults only (empty config/state dirs under a fake HOME).
    root = base / "defaults"
    add(
        "defaults-only",
        "No env/.env/settings.json anywhere: field defaults wins.",
        [f"{cfg}:174-181 (port/library defaults)", f"{cfg}:201-204 (player default)"],
        {"env": {}, "dotenv_files": {}, "settings_json": None, "init_kwargs": {}},
        _cfg_case(root),
    )

    # 2. settings.json only (canonical alias keys).
    root = base / "json-alias"
    add(
        "settings-json-alias-keys",
        "settings.json with canonical env-alias keys.",
        [f"{cfg}:261-262", f"{cfg}:288-292"],
        {
            "settings_json": {
                "CIRCLEFLIX_LIBRARY": "<CASE_TMP>/json-library",
                "CIRCLEFLIX_PORT": 21001,
                "CIRCLEFLIX_PLAYER": "mpv",
            }
        },
        _cfg_case(
            root,
            files={
                "config/settings.json": json.dumps(
                    {
                        "CIRCLEFLIX_LIBRARY": str(root / "json-library"),
                        "CIRCLEFLIX_PORT": 21001,
                        "CIRCLEFLIX_PLAYER": "mpv",
                    }
                )
            },
        ),
    )

    # 3. settings.json with plain field names.
    root = base / "json-fieldnames"
    add(
        "settings-json-field-names",
        "settings.json accepts field names as well as alias keys "
        "(config.py:261-262 claims both; probed here).",
        [f"{cfg}:261-262"],
        {
            "settings_json": {
                "library_path": "<CASE_TMP>/field-library",
                "port": 21002,
                "player": "vlc",
            }
        },
        _cfg_case(
            root,
            files={
                "config/settings.json": json.dumps(
                    {
                        "library_path": str(root / "field-library"),
                        "port": 21002,
                        "player": "vlc",
                    }
                )
            },
        ),
    )

    # 4. config .env only.
    root = base / "dotenv-only"
    add(
        "dotenv-config-only",
        "config_dir/.env alone (installer/Linux-service layout).",
        [f"{cfg}:274-283", f"{cfg}:279-283"],
        {
            "dotenv_files": {
                "config/.env": "CIRCLEFLIX_LIBRARY=<CASE_TMP>/dotenv-library\nCIRCLEFLIX_PORT=21003\nCIRCLEFLIX_PLAYER=mpc\n"
            }
        },
        _cfg_case(
            root,
            files={
                "config/.env": (
                    f"CIRCLEFLIX_LIBRARY={root / 'dotenv-library'}\n"
                    "CIRCLEFLIX_PORT=21003\nCIRCLEFLIX_PLAYER=mpc\n"
                )
            },
        ),
    )

    # 5. OS env only.
    root = base / "env-only"
    add(
        "os-env-only",
        "OS environment alone.",
        [f"{cfg}:250-251", f"{cfg}:284-286"],
        {
            "env": {
                "CIRCLEFLIX_LIBRARY": "<CASE_TMP>/env-library",
                "CIRCLEFLIX_PORT": "21004",
                "CIRCLEFLIX_PLAYER": "vlc",
            }
        },
        _cfg_case(
            root,
            env_extra={
                "CIRCLEFLIX_LIBRARY": str(root / "env-library"),
                "CIRCLEFLIX_PORT": "21004",
                "CIRCLEFLIX_PLAYER": "vlc",
            },
        ),
    )

    # 6. Init kwargs only.
    root = base / "init-only"
    add(
        "init-kwargs-only",
        "Explicit Settings(...) kwargs are the top layer.",
        [f"{cfg}:150-151", f"{cfg}:284-285"],
        {
            "init_kwargs": {
                "library_path": "<CASE_TMP>/init-library",
                "port": 21005,
                "player": "none",
            }
        },
        _cfg_case(
            root,
            init={
                "library_path": str(root / "init-library"),
                "port": 21005,
                "player": "none",
                "_env_file": None,
            },
        ),
    )
    # NOTE: _env_file in init kwargs makes pydantic-settings use the
    # passed dotenv source; see case notes in the report. The probe above
    # still layers env/json underneath for the other keys.

    # 7. Full stack: env beats .env beats settings.json.
    root = base / "full-stack"
    add(
        "precedence-env-over-dotenv-over-json",
        "All three file/env layers set distinct values per field; "
        "OS env wins every field.",
        [f"{cfg}:251 (layer order)", f"{cfg}:284-294"],
        {
            "env": {
                "CIRCLEFLIX_LIBRARY": "<CASE_TMP>/env-lib",
                "CIRCLEFLIX_PORT": "21011",
                "CIRCLEFLIX_PLAYER": "vlc",
            },
            "dotenv_files": {
                "config/.env": "CIRCLEFLIX_LIBRARY=<CASE_TMP>/dotenv-lib\n..."
            },
            "settings_json": {
                "CIRCLEFLIX_LIBRARY": "<CASE_TMP>/json-lib",
                "CIRCLEFLIX_PORT": 21012,
                "CIRCLEFLIX_PLAYER": "mpv",
            },
        },
        _cfg_case(
            root,
            env_extra={
                "CIRCLEFLIX_LIBRARY": str(root / "env-lib"),
                "CIRCLEFLIX_PORT": "21011",
                "CIRCLEFLIX_PLAYER": "vlc",
            },
            files={
                "config/.env": (
                    f"CIRCLEFLIX_LIBRARY={root / 'dotenv-lib'}\n"
                    "CIRCLEFLIX_PORT=21013\nCIRCLEFLIX_PLAYER=mpc\n"
                ),
                "config/settings.json": json.dumps(
                    {
                        "CIRCLEFLIX_LIBRARY": str(root / "json-lib"),
                        "CIRCLEFLIX_PORT": 21012,
                        "CIRCLEFLIX_PLAYER": "mpv",
                    }
                ),
            },
        ),
    )

    # 8. .env beats settings.json (no OS env).
    root = base / "dotenv-over-json"
    add(
        "precedence-dotenv-over-json",
        "config .env outranks settings.json for every field.",
        [f"{cfg}:251", f"{cfg}:287-293"],
        {
            "dotenv_files": {"config/.env": "CIRCLEFLIX_PORT=21023\n..."},
            "settings_json": {"CIRCLEFLIX_PORT": 21022},
        },
        _cfg_case(
            root,
            files={
                "config/.env": (
                    f"CIRCLEFLIX_LIBRARY={root / 'dotenv-lib'}\n"
                    "CIRCLEFLIX_PORT=21023\nCIRCLEFLIX_PLAYER=mpc\n"
                ),
                "config/settings.json": json.dumps(
                    {
                        "CIRCLEFLIX_LIBRARY": str(root / "json-lib"),
                        "CIRCLEFLIX_PORT": 21022,
                        "CIRCLEFLIX_PLAYER": "mpv",
                    }
                ),
            },
        ),
    )

    # 9. Init beats OS env.
    root = base / "init-over-env"
    add(
        "precedence-init-over-env",
        "Init kwargs outrank OS env.",
        [f"{cfg}:150-152", f"{cfg}:284-285"],
        {
            "env": {"CIRCLEFLIX_PORT": "21031"},
            "init_kwargs": {"library_path": "<CASE_TMP>/init-lib", "port": 21032},
        },
        _cfg_case(
            root,
            env_extra={
                "CIRCLEFLIX_LIBRARY": str(root / "env-lib"),
                "CIRCLEFLIX_PORT": "21031",
                "CIRCLEFLIX_PLAYER": "vlc",
            },
            init={
                "library_path": str(root / "init-lib"),
                "port": 21032,
                "player": "none",
                "_env_file": None,
            },
        ),
    )

    # 10. Installer-seeded .env shadows a later in-app settings.json choice.
    root = base / "installer-shadow"
    add(
        "installer-seeded-dotenv-shadows-settings-json",
        "Windows installer seeds CIRCLEFLIX_LIBRARY into config .env only "
        "when no .env and no settings.json library key exists yet "
        "(circleflix.iss WriteLibraryEnv). Once seeded, the .env layer "
        "outranks settings.json, so a later in-app library PATCH (which "
        "writes settings.json, settings.py patch_library_settings) is "
        "shadowed on the next restart until the .env line is removed.",
        [
            "packaging/windows/circleflix.iss:277-289 (seed + guard)",
            "packaging/windows/circleflix.iss:159-162 (wizard page note)",
            "backend/app/api/settings.py:484-486 (in-app PATCH writes json)",
            f"{cfg}:251",
            f"{cfg}:287-292",
        ],
        {
            "dotenv_files": {
                "config/.env": "CIRCLEFLIX_LIBRARY=<CASE_TMP>/installer-seeded-library\n"
            },
            "settings_json": {
                "CIRCLEFLIX_LIBRARY": "<CASE_TMP>/inapp-library",
                "CIRCLEFLIX_PORT": 21041,
            },
            "notes": "port has no .env line, so the json value applies per-field",
        },
        _cfg_case(
            root,
            files={
                "config/.env": f"CIRCLEFLIX_LIBRARY={root / 'installer-seeded-library'}\n",
                "config/settings.json": json.dumps(
                    {
                        "CIRCLEFLIX_LIBRARY": str(root / "inapp-library"),
                        "CIRCLEFLIX_PORT": 21041,
                    }
                ),
            },
        ),
    )

    # 11. Library alias precedence inside one layer.
    root = base / "alias-both"
    add(
        "alias-library-vs-library-path",
        "Both CIRCLEFLIX_LIBRARY and CIRCLEFLIX_LIBRARY_PATH set in OS "
        "env: AliasChoices order (config.py:180) decides.",
        [f"{cfg}:178-181"],
        {
            "env": {
                "CIRCLEFLIX_LIBRARY": "<CASE_TMP>/alias-library",
                "CIRCLEFLIX_LIBRARY_PATH": "<CASE_TMP>/alias-library-path",
            }
        },
        _cfg_case(
            root,
            env_extra={
                "CIRCLEFLIX_LIBRARY": str(root / "alias-library"),
                "CIRCLEFLIX_LIBRARY_PATH": str(root / "alias-library-path"),
            },
        ),
    )

    # 12a/12b. Player normalization.
    for case_id, raw, desc in [
        (
            "player-normalization-case-space",
            " VLC ",
            "Player value is stripped/lowercased (config.py:301-309).",
        ),
        (
            "player-normalization-bogus",
            "totem",
            "Unknown player values coerce to 'auto' (config.py:303-309); "
            "no validation error.",
        ),
    ]:
        root = base / case_id
        add(
            case_id,
            desc,
            [f"{cfg}:201-204", f"{cfg}:301-309"],
            {"env": {"CIRCLEFLIX_PLAYER": raw}},
            _cfg_case(root, env_extra={"CIRCLEFLIX_PLAYER": raw}),
        )

    # 13. Portable via env var (pure resolver probe; portable base is a
    # tmp dir -- never the dev checkout, whose data/ must stay untouched).
    root = base / "portable-env"
    add(
        "portable-via-env-var",
        "CIRCLEFLIX_PORTABLE=1: config=<base>/data, state=<base>/data/state.",
        [f"{cfg}:32", f"{cfg}:53-57", f"{cfg}:78-80", f"{cfg}:109-111"],
        {"env": {"CIRCLEFLIX_PORTABLE": "1"}, "portable_base": "<CASE_TMP>/base"},
        _cfg_case(root, probe="resolve", env_extra={"CIRCLEFLIX_PORTABLE": "1"}),
    )

    # 14. Portable via portable.txt sentinel file.
    root = base / "portable-file"
    (root / "base").mkdir(parents=True, exist_ok=True)
    (root / "base" / "portable.txt").write_text("", encoding="utf-8")
    add(
        "portable-via-portable-txt",
        "A portable.txt beside the base dir selects portable mode even "
        "without the env var (packaging/windows/build-portable.sh:48).",
        [f"{cfg}:53-57", "packaging/windows/build-portable.sh:48"],
        {"portable_base": "<CASE_TMP>/base", "files": ["base/portable.txt"]},
        _cfg_case(root, probe="resolve"),
    )

    # 15. Explicit config/state env overrides beat portable mode.
    root = base / "portable-overridden"
    add(
        "portable-overridden-by-config-env",
        "CIRCLEFLIX_CONFIG_DIR / CIRCLEFLIX_STATE_DIR are checked before "
        "portable mode (config.py:74-80, 105-111).",
        [f"{cfg}:74-80", f"{cfg}:105-111"],
        {
            "env": {
                "CIRCLEFLIX_PORTABLE": "1",
                "CIRCLEFLIX_CONFIG_DIR": "<CASE_TMP>/explicit-config",
            },
            "portable_base": "<CASE_TMP>/base",
        },
        _cfg_case(
            root,
            probe="resolve",
            env_extra={
                "CIRCLEFLIX_PORTABLE": "1",
                "CIRCLEFLIX_CONFIG_DIR": str(root / "explicit-config"),
            },
        ),
    )

    # 16. Project-root .env vs config .env (PROJECT_ROOT redirected in the
    # probe subprocess; the real checkout tree is never written).
    root = base / "project-vs-config"
    fake_project = root / "fake-project"
    fake_project.mkdir(parents=True, exist_ok=True)
    (fake_project / ".env").write_text(
        f"CIRCLEFLIX_PORT=21051\nCIRCLEFLIX_LIBRARY={fake_project / 'project-lib'}\n",
        encoding="utf-8",
    )
    add(
        "project-dotenv-vs-config-dotenv",
        "Non-frozen .env search order is [PROJECT_ROOT/.env, "
        "config_dir/.env] with the config file winning per key "
        "(config.py:253-256, 274-283); keys absent from the config .env "
        "still fall through to the project .env. PROJECT_ROOT is "
        "redirected inside the probe so no real checkout .env is read "
        "or written.",
        [f"{cfg}:253-256", f"{cfg}:274-283"],
        {
            "dotenv_files": {
                "<PROJECT>/.env": "CIRCLEFLIX_PORT=21051\nCIRCLEFLIX_LIBRARY=<PROJECT>/project-lib\n",
                "config/.env": "CIRCLEFLIX_LIBRARY=<CASE_TMP>/config-lib\n",
            }
        },
        _cfg_case(
            root,
            files={"config/.env": f"CIRCLEFLIX_LIBRARY={root / 'config-lib'}\n"},
            project_root=fake_project,
        ),
    )

    # 17. Frozen builds skip the project-root .env entirely.
    root = base / "frozen-skips-project"
    fake_project2 = root / "fake-project"
    fake_project2.mkdir(parents=True, exist_ok=True)
    (fake_project2 / ".env").write_text("CIRCLEFLIX_PORT=21061\n", encoding="utf-8")
    add(
        "frozen-skips-project-dotenv",
        "With sys.frozen set, only config_dir/.env is read "
        "(config.py:257-260, 274-277). Probed by setting sys.frozen in "
        "the subprocess before constructing Settings.",
        [f"{cfg}:257-260", f"{cfg}:274-278"],
        {"dotenv_files": {"<PROJECT>/.env": "CIRCLEFLIX_PORT=21061\n"}},
        _cfg_case(root, project_root=fake_project2, frozen=True),
    )

    # 18. Malformed settings.json fails fast.
    root = base / "malformed-json"
    add(
        "malformed-settings-json-fails-fast",
        "A malformed settings.json raises at startup instead of being "
        "ignored (config.py:262-264).",
        [f"{cfg}:262-264", f"{cfg}:288-292"],
        {"settings_json_raw": "{ not json"},
        _cfg_case(root, files={"config/settings.json": "{ not json"}),
    )

    # 19. Init state_dir does not relocate the default db_path.
    root = base / "state-dir-init-db"
    add(
        "init-state-dir-does-not-relocate-default-db",
        "db_path's default_factory resolves the env state dir; passing "
        "state_dir= at init changes state_dir but not the default "
        "db_path (config.py:166-169, 190-195). config_dir has the same "
        "shape (config.py:158-161): init does not change where "
        ".env/settings.json were read from.",
        [f"{cfg}:158-169", f"{cfg}:190-195"],
        {
            "init_kwargs": {"state_dir": "<CASE_TMP>/init-state"},
            "env": {"CIRCLEFLIX_STATE_DIR": "<CASE_TMP>/state"},
        },
        _cfg_case(
            root,
            init={
                "state_dir": str(root / "init-state"),
                "_env_file": None,
            },
        ),
    )

    return {
        "description": (
            "Effective Settings values per precedence combination. "
            "Layer order (highest first): init kwargs > OS env > "
            ".env > settings.json > defaults (config.py:251). "
            "<CASE_TMP> is the per-case hermetic dir. Every case was "
            "probed by constructing Settings in a subprocess with a "
            "scrubbed environment (HOME, config/state dirs redirected)."
        ),
        "precedence": [
            "init kwargs",
            "OS environment",
            ".env (config_dir/.env wins over PROJECT_ROOT/.env)",
            "settings.json (in config_dir, env-resolved)",
            "field defaults",
        ],
        "cases": cases,
    }


def main() -> None:
    if MEDIA_FILE is None:
        raise SystemExit(
            "No media file found. Tried:\n"
            + "\n".join(f"  {p}" for p in MEDIA_CANDIDATES if p)
            + "\nSet PARITY_MEDIA_FILE to a real .mkv (h264/aac/subs). "
            "The file is only ffprobe-probed, never written."
        )
    _wipe_run_root()

    # OpenAPI + goldens share the seeded golden DB.
    settings = _golden_settings("golden.db")
    init_db(settings)

    def override_get_session():
        session = get_session_factory()()
        try:
            yield session
        finally:
            session.close()

    # Seed via a direct session (same engine init_db opened).
    session = get_session_factory()()
    try:
        ids = _seed(session)
    finally:
        session.close()
    reset_engine()

    # capture_openapi_and_goldens re-opens the same DB file; the engine
    # was reset above so no stale connection survives the seed commit.
    openapi, golden = capture_openapi_and_goldens(ids)
    schema_sql = capture_schema()
    seed_rows = capture_seed_rows(ids)
    matrix = capture_config_matrix()

    (OUT_DIR / "openapi.json").write_text(
        json.dumps(openapi, indent=2) + "\n", encoding="utf-8"
    )
    (OUT_DIR / "golden-endpoints.json").write_text(
        json.dumps(golden, indent=2) + "\n", encoding="utf-8"
    )
    (OUT_DIR / "schema.sql").write_text(schema_sql, encoding="utf-8")
    (OUT_DIR / "seed-rows.json").write_text(
        json.dumps(seed_rows, indent=2) + "\n", encoding="utf-8"
    )
    (OUT_DIR / "config-matrix.json").write_text(
        json.dumps(matrix, indent=2) + "\n", encoding="utf-8"
    )
    # Final secret sweep across every fixture.
    for name in (
        "openapi.json",
        "golden-endpoints.json",
        "schema.sql",
        "seed-rows.json",
        "config-matrix.json",
    ):
        text = (OUT_DIR / name).read_text(encoding="utf-8")
        assert FAKE_TMDB_KEY not in text, f"secret leak in {name}"
    print(f"media_file={MEDIA_FILE}")
    print(f"ids={ids}")
    print(
        "wrote openapi.json golden-endpoints.json schema.sql "
        "seed-rows.json config-matrix.json"
    )


if __name__ == "__main__":
    main()
