"""Phase-1 parity capture: legacy-DB migration fixtures.

Run (from the worktree root, no installs, no server ports):

    PYTHONPATH=<worktree>/backend \
    <main-checkout>/.venv/bin/python testdata/parity/legacy-db/capture_legacy.py

Outputs (all in this directory):
  circleflix-legacy.db     single-file SQLite backup (backup API after
                           WAL checkpoint) of a Python-init_db database
                           seeded with the Phase-0 pinned rows
  settings-legacy.json     legacy settings.json (library_path=A,
                           player, port)
  dotEnv-legacy.txt        legacy .env (CIRCLEFLIX_LIBRARY=B wins over
                           settings.json; synthetic fake TMDB key)
  malformed-settings.json  invalid JSON for startup-failure parity
  expected.json            machine-checkable expectations for Go tests

Hermetic state lives under
``~/.cache/agent-tmp/opencode/go-phase1-qa/legacy-run``
(override with ``PARITY_QA_DIR``) and is wiped at the start of each run.

The script re-execs itself once with ``PYTHONHASHSEED=0``: SQLAlchemy
``create_all`` emits indexes in hash-dependent order (Phase-0 finding),
which changes sqlite_master rowid/page layout and therefore backup
bytes between processes. Pinning the hash seed makes the produced DB
byte-stable on a given Python/SQLite version. The SQLite library
version number stored in the file header (bytes 96-99) still depends
on the capture host's SQLite; Go tests must compare logical content
(schema SQL + rows), never raw file hashes across hosts.

SQLite behavior relied on (verified against sqlite.org docs):
- The online backup API makes the destination "a consistent and
  up-to-date snapshot" of the source (https://sqlite.org/backup.html);
  Python's ``sqlite3.Connection.backup`` wraps that API.
- ``PRAGMA wal_checkpoint(TRUNCATE)`` checkpoints all frames and
  truncates the WAL to zero bytes, after which the main database file
  alone is complete
  (https://www.sqlite.org/c3ref/wal_checkpoint_v2.html).

``dest_path`` in the seeded jobs is the literal string ``<MEDIA_FILE>``
(the same placeholder ``../seed-rows.json`` uses), and
``size_bytes``/``bytes_downloaded`` are pinned from
``../seed-rows.json`` — no media file is read and no host path leaks
into the fixture. The fake TMDB key is synthetic (see dotEnv-legacy.txt
header); capture never prints it (only its SHA-256).
"""

import hashlib
import json
import os
import shutil
import sqlite3
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

# Pin hash randomization before anything hash-ordered happens (see
# docstring). Re-exec once; the marker env prevents a restart loop.
if os.environ.get("PYTHONHASHSEED") != "0" and not os.environ.get(
    "_PARITY_LEGACY_REEXEC"
):
    env = dict(os.environ, PYTHONHASHSEED="0", _PARITY_LEGACY_REEXEC="1")
    os.execve(sys.executable, [sys.executable, str(Path(__file__).resolve())], env)

OUT_DIR = Path(__file__).resolve().parent
PARITY_DIR = OUT_DIR.parent
SEED_ROWS_PATH = PARITY_DIR / "seed-rows.json"
SCHEMA_SQL_PATH = PARITY_DIR / "schema.sql"
BACKEND_DIR = OUT_DIR.parents[2] / "backend"

QA_ROOT = Path(
    os.environ.get(
        "PARITY_QA_DIR",
        str(Path.home() / ".cache" / "agent-tmp" / "opencode" / "go-phase1-qa"),
    )
)
RUN_ROOT = QA_ROOT / "legacy-run"
CONFIG_DIR = RUN_ROOT / "config"
STATE_DIR = RUN_ROOT / "state"
LIBRARY_DIR = RUN_ROOT / "library"

# Hermetic dirs must be set before Settings() is constructed anywhere
# (mirrors capture.py / tests/conftest.py). Importing app.config alone
# builds nothing, but app.db/app.models imports are side-effect free.
os.environ["CIRCLEFLIX_CONFIG_DIR"] = str(CONFIG_DIR)
os.environ["CIRCLEFLIX_STATE_DIR"] = str(STATE_DIR)
os.environ["CIRCLEFLIX_NOTIFICATIONS"] = "0"
# A leaked real key must never reach the fixtures.
os.environ.pop("CIRCLEFLIX_TMDB_API_KEY", None)
os.environ.pop("TMDB_API_KEY", None)
os.environ.pop("CIRCLEFLIX_LIBRARY", None)
os.environ.pop("CIRCLEFLIX_LIBRARY_PATH", None)
os.environ.pop("CIRCLEFLIX_PLAYER", None)
os.environ.pop("CIRCLEFLIX_PORT", None)

from app.config import Settings  # noqa: E402
from app.db import get_session_factory, init_db, reset_engine  # noqa: E402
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

# Same pinned timestamps as testdata/parity/capture.py (_seed).
TV_CREATED = datetime(2026, 1, 1, 12, 0, 0, tzinfo=timezone.utc)
MOVIE_CREATED = datetime(2026, 1, 3, 12, 0, 0, tzinfo=timezone.utc)
WATCHED_AT = datetime(2026, 1, 2, 12, 0, 0, tzinfo=timezone.utc)
JOB_CREATED = datetime(2026, 1, 4, 12, 0, 0, tzinfo=timezone.utc)

# Synthetic credential. NOT a real TMDB key (no account holds it, it is
# published here deliberately as a recognisable fake). Go Phase-1 tests
# assert it round-trips legacy .env -> config.json and is never emitted
# by any API response. This script never prints the value.
FAKE_TMDB_KEY = "parity-fake-tmdb-key-not-a-real-secret-0000000000"
FAKE_TMDB_KEY_SHA256 = hashlib.sha256(FAKE_TMDB_KEY.encode()).hexdigest()

# Legacy config pair values (plain strings, no host paths).
LIBRARY_SETTINGS_A = "/srv/circleflix/library-settings-json"
LIBRARY_DOTENV_B = "/srv/circleflix/library-dotenv"
LEGACY_PLAYER = "mpv"
LEGACY_PORT = 18799

# dest_path placeholder, identical to ../seed-rows.json.
DEST_PATH = "<MEDIA_FILE>"

TABLES = ("titles", "seasons", "episodes", "download_jobs", "sources")


def _load_seed_rows() -> dict:
    return json.loads(SEED_ROWS_PATH.read_text(encoding="utf-8"))


def _wipe_run_root() -> None:
    assert RUN_ROOT.name == "legacy-run" and ".cache" in str(RUN_ROOT), RUN_ROOT
    shutil.rmtree(RUN_ROOT, ignore_errors=True)
    for directory in (CONFIG_DIR, STATE_DIR, LIBRARY_DIR, RUN_ROOT / "home"):
        directory.mkdir(parents=True, exist_ok=True)


def _seed(session, media_size: int) -> dict:
    """Same rows as capture.py:_seed, except dest_path/size are pinned
    placeholders from ../seed-rows.json instead of a host media file."""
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

    job1 = DownloadJob(
        episode_id=ep1.id,
        title_id=tv.id,
        url=ep1.file_url,
        dest_path=DEST_PATH,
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
        dest_path=DEST_PATH,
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
    }


def _fetch_tables(db_path: Path) -> dict:
    conn = sqlite3.connect(f"file:{db_path}?immutable=1", uri=True)
    conn.row_factory = sqlite3.Row
    try:
        return {
            table: [
                dict(r)
                for r in conn.execute(f"SELECT * FROM {table} ORDER BY id").fetchall()
            ]
            for table in TABLES
        }
    finally:
        conn.close()


def _schema_objects(db_path: Path) -> list:
    conn = sqlite3.connect(f"file:{db_path}?immutable=1", uri=True)
    try:
        rows = conn.execute(
            "SELECT type, name, tbl_name, sql FROM sqlite_master "
            "WHERE sql IS NOT NULL ORDER BY (type = 'index'), name"
        ).fetchall()
    finally:
        conn.close()
    return [
        {"type": t, "name": n, "tbl_name": tbl, "sql": sql.rstrip().rstrip(";")}
        for (t, n, tbl, sql) in rows
    ]


def _expected_schema_sql_set() -> set:
    """Statement set parsed from ../schema.sql (the Phase-0 contract)."""
    statements = set()
    for chunk in SCHEMA_SQL_PATH.read_text(encoding="utf-8").split(";\n"):
        lines = [
            line
            for line in chunk.splitlines()
            if line.strip() and not line.lstrip().startswith("--")
        ]
        if lines:
            statements.add("\n".join(lines).rstrip())
    return statements


def _make_legacy_db(media_size: int) -> dict:
    """init_db + seed, WAL-checkpoint, backup API into a fresh file."""
    src_path = RUN_ROOT / "legacy-src.db"
    staged_path = RUN_ROOT / "backup-staged.db"
    settings = Settings(
        _env_file=None,
        db_path=src_path,
        library_path=LIBRARY_DIR,
        state_dir=STATE_DIR,
        config_dir=CONFIG_DIR,
        port=18765,
        player="none",
        tmdb_api_key=None,
        update_check_enabled=False,
    )
    init_db(settings)
    session = get_session_factory()()
    try:
        ids = _seed(session, media_size)
    finally:
        session.close()
    reset_engine()  # closes the SQLAlchemy pool; WAL may still own frames

    src = sqlite3.connect(str(src_path))
    try:
        journal_mode = src.execute("PRAGMA journal_mode").fetchone()[0]
        # TRUNCATE: checkpoint every frame and shrink the WAL to zero
        # bytes, so the main file alone is complete before backup.
        checkpoint = src.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()
        assert checkpoint[0] == 0, f"WAL checkpoint busy: {checkpoint}"
        assert journal_mode == "wal", journal_mode
        staged_path.unlink(missing_ok=True)
        dest = sqlite3.connect(str(staged_path))
        try:
            src.backup(dest)
            integrity = dest.execute("PRAGMA integrity_check").fetchone()[0]
            assert integrity == "ok", integrity
            assert dest.execute("PRAGMA foreign_key_check").fetchall() == []
        finally:
            dest.close()
    finally:
        src.close()

    info = {
        "ids": ids,
        "journal_mode_source": journal_mode,
        "wal_checkpoint_truncate": list(checkpoint),
    }
    # Publish: copy the verified staged backup (never open the shipped
    # file read-write here, which would create -wal/-shm sidecars).
    final_path = OUT_DIR / "circleflix-legacy.db"
    shutil.copyfile(staged_path, final_path)
    for sidecar in (
        OUT_DIR / "circleflix-legacy.db-wal",
        OUT_DIR / "circleflix-legacy.db-shm",
    ):
        sidecar.unlink(missing_ok=True)
    return info


def _storage_facts(db_path: Path) -> dict:
    """Actual stored representations: typeof() + distinct enum values."""
    conn = sqlite3.connect(f"file:{db_path}?immutable=1", uri=True)
    try:

        def typeof(table, column):
            row = conn.execute(
                f"SELECT DISTINCT typeof({column}) FROM {table} "
                f"WHERE {column} IS NOT NULL ORDER BY 1"
            ).fetchall()
            return [r[0] for r in row]

        def enum_values(table, column):
            return [
                r[0]
                for r in conn.execute(
                    f"SELECT DISTINCT {column} FROM {table} ORDER BY 1"
                ).fetchall()
            ]

        page_size = conn.execute("PRAGMA page_size").fetchone()[0]
        page_count = conn.execute("PRAGMA page_count").fetchone()[0]
        user_version = conn.execute("PRAGMA user_version").fetchone()[0]
        # NOTE: PRAGMA journal_mode over an immutable=1 connection
        # reports "delete" regardless of the header; the header bytes
        # (18=write version, 19=read version) are the truth. 2/2 = WAL.
        header = db_path.read_bytes()[:100]
        write_version, read_version = header[18], header[19]
        assert len(header) == 100
        typeof_map = {
            "titles.kind": typeof("titles", "kind"),
            "titles.genres": typeof("titles", "genres"),
            "titles.rating": typeof("titles", "rating"),
            "titles.auto_download_next": typeof("titles", "auto_download_next"),
            "episodes.status": typeof("episodes", "status"),
            "episodes.progress_seconds": typeof("episodes", "progress_seconds"),
            "download_jobs.status": typeof("download_jobs", "status"),
            "download_jobs.bytes_downloaded": typeof(
                "download_jobs", "bytes_downloaded"
            ),
            "sources.is_preferred": typeof("sources", "is_preferred"),
        }
        enums = {
            "titles.kind": enum_values("titles", "kind"),
            "episodes.status": enum_values("episodes", "status"),
            "download_jobs.status": enum_values("download_jobs", "status"),
        }
    finally:
        conn.close()
    return {
        "page_size": page_size,
        "page_count": page_count,
        "user_version": user_version,
        "header_file_format_write_version": write_version,
        "header_file_format_read_version": read_version,
        "typeof": typeof_map,
        "enum_storage": enums,
    }


# Legacy config pair contents. settings.json uses canonical alias keys
# (what the in-app settings PATCH writes); the .env uses the same keys.
SETTINGS_LEGACY = {
    "CIRCLEFLIX_LIBRARY": LIBRARY_SETTINGS_A,
    "CIRCLEFLIX_PLAYER": LEGACY_PLAYER,
    "CIRCLEFLIX_PORT": LEGACY_PORT,
}

DOTENV_LEGACY = (
    "# Synthetic CircleFlix parity fixture -- NOT a real TMDB key.\n"
    "# Go tests must assert this fake value round-trips legacy .env ->\n"
    "# config.json and is never printed by any API response.\n"
    f"CIRCLEFLIX_LIBRARY={LIBRARY_DOTENV_B}\n"
    f"CIRCLEFLIX_TMDB_API_KEY={FAKE_TMDB_KEY}\n"
)

MALFORMED_SETTINGS = (
    "{\n"
    f'  "CIRCLEFLIX_LIBRARY": "{LIBRARY_SETTINGS_A}",\n'
    f'  "CIRCLEFLIX_PLAYER": "{LEGACY_PLAYER}",\n'
)


_SETTINGS_PROBE = """
import hashlib, json, os
import app.config as cfg
cfg.PROJECT_ROOT = __import__("pathlib").Path(os.environ["PARITY_EMPTY_PROJECT"])
from app.config import Settings
try:
    s = Settings()
    print(json.dumps({
        "ok": True,
        "library_path": str(s.library_path),
        "port": s.port,
        "player": s.player,
        "tmdb_configured": bool(s.tmdb_api_key),
        "tmdb_api_key_sha256": (
            hashlib.sha256(s.tmdb_api_key.encode()).hexdigest()
            if s.tmdb_api_key else None
        ),
    }))
except Exception as exc:
    print(json.dumps({
        "ok": False,
        "error_type": type(exc).__name__,
        "error": str(exc),
    }))
"""


def _probe_settings(config_files: dict) -> dict:
    """Construct Settings() in a scrubbed subprocess against the given
    {filename: content} config dir. Returns the probe dict."""
    probe_root = RUN_ROOT / (
        "probe-" + str(abs(hash(tuple(sorted(config_files.items())))) % 10**8)
    )
    config_dir = probe_root / "config"
    state_dir = probe_root / "state"
    config_dir.mkdir(parents=True, exist_ok=True)
    state_dir.mkdir(parents=True, exist_ok=True)
    empty_project = probe_root / "empty-project"
    empty_project.mkdir(parents=True, exist_ok=True)
    for name, content in config_files.items():
        (config_dir / name).write_text(content, encoding="utf-8")
    env = {
        "PATH": os.environ.get("PATH", ""),
        "HOME": str(RUN_ROOT / "home"),
        "PYTHONPATH": str(BACKEND_DIR),
        "PYTHONDONTWRITEBYTECODE": "1",
        "PYTHONHASHSEED": "0",
        "CIRCLEFLIX_CONFIG_DIR": str(config_dir),
        "CIRCLEFLIX_STATE_DIR": str(state_dir),
        "PARITY_EMPTY_PROJECT": str(empty_project),
    }
    proc = subprocess.run(
        [sys.executable, "-c", _SETTINGS_PROBE],
        env=env,
        cwd=str(probe_root),
        capture_output=True,
        text=True,
        timeout=60,
    )
    if proc.returncode != 0:
        raise RuntimeError(f"settings probe failed: {proc.stderr[-2000:]}")
    return json.loads(proc.stdout.strip().splitlines()[-1])


def main() -> None:
    seed_rows = _load_seed_rows()
    media_size = seed_rows["media_file"]["size_bytes"]

    _wipe_run_root()
    db_info = _make_legacy_db(media_size)
    db_path = OUT_DIR / "circleflix-legacy.db"

    # Cross-reference: shipped DB rows must equal ../seed-rows.json
    # tables exactly (ids, timestamps, enum spellings, placeholders).
    tables = _fetch_tables(db_path)
    assert tables == seed_rows["tables"], "legacy DB rows diverge from seed-rows.json"

    # Schema fingerprint: object SQL set must equal ../schema.sql.
    objects = _schema_objects(db_path)
    assert {o["sql"] for o in objects} == _expected_schema_sql_set(), (
        "legacy DB schema diverges from ../schema.sql"
    )
    storage = _storage_facts(db_path)
    integrity_conn = sqlite3.connect(f"file:{db_path}?immutable=1", uri=True)
    try:
        integrity = integrity_conn.execute("PRAGMA integrity_check").fetchone()[0]
        assert integrity == "ok", integrity
        assert integrity_conn.execute("PRAGMA foreign_key_check").fetchall() == []
    finally:
        integrity_conn.close()

    # Legacy config pair fixtures.
    (OUT_DIR / "settings-legacy.json").write_text(
        json.dumps(SETTINGS_LEGACY, indent=2) + "\n", encoding="utf-8"
    )
    (OUT_DIR / "dotEnv-legacy.txt").write_text(DOTENV_LEGACY, encoding="utf-8")
    (OUT_DIR / "malformed-settings.json").write_text(
        MALFORMED_SETTINGS, encoding="utf-8"
    )

    # Probe the pair under real Python precedence (no OS env overrides).
    probe = _probe_settings(
        {
            "settings.json": (OUT_DIR / "settings-legacy.json").read_text("utf-8"),
            ".env": DOTENV_LEGACY,
        }
    )
    assert probe["ok"], probe
    assert probe["library_path"] == LIBRARY_DOTENV_B, probe  # dotenv beats json
    assert probe["player"] == LEGACY_PLAYER, probe
    assert probe["port"] == LEGACY_PORT, probe
    assert probe["tmdb_configured"] is True, probe
    assert probe["tmdb_api_key_sha256"] == FAKE_TMDB_KEY_SHA256, probe

    malformed = _probe_settings({"settings.json": MALFORMED_SETTINGS})
    assert not malformed["ok"], malformed

    episodes = []
    for ep in tables["episodes"]:
        episodes.append(
            {
                "id": ep["id"],
                "title_id": ep["title_id"],
                "season_number": ep["season_number"],
                "number": ep["number"],
                "name": ep["name"],
                "status": ep["status"],
                "watched": ep["watched_at"] is not None,
                "watched_at": ep["watched_at"],
                "progress_seconds": ep["progress_seconds"],
                "runtime_seconds": ep["runtime_seconds"],
            }
        )
    jobs = [
        {
            "id": j["id"],
            "episode_id": j["episode_id"],
            "title_id": j["title_id"],
            "status": j["status"],
            "dest_path": j["dest_path"],
            "aria2_gid": j["aria2_gid"],
            "bytes_downloaded": j["bytes_downloaded"],
            "total_bytes": j["total_bytes"],
        }
        for j in tables["download_jobs"]
    ]
    titles = [
        {
            "id": t["id"],
            "kind": t["kind"],
            "name": t["name"],
            "year": t["year"],
            "genres": json.loads(t["genres"]),
            "rating": t["rating"],
            "tvmaze_id": t["tvmaze_id"],
            "tmdb_id": t["tmdb_id"],
            "auto_download_next": bool(t["auto_download_next"]),
            "created_at": t["created_at"],
        }
        for t in tables["titles"]
    ]

    expected = {
        "description": (
            "Machine-checkable expectations for Go Phase-1 migration/"
            "legacy-config conversion tests. DB row values are the raw "
            "stored values from circleflix-legacy.db (cross-reference "
            "../seed-rows.json); config values are the effective values "
            "under Python precedence probed by capture_legacy.py."
        ),
        "db": {
            "file": "circleflix-legacy.db",
            "production": (
                "Python init_db + seed, PRAGMA wal_checkpoint(TRUNCATE), "
                "sqlite3 backup API into a fresh file. Single file; no "
                "-wal/-shm sidecars ship. Header file-format read/write "
                "versions are 2/2 (WAL) inherited from the source."
            ),
            "integrity_check": integrity,
            "foreign_key_check": "ok (no rows)",
            "journal_mode_source": db_info["journal_mode_source"],
            "wal_checkpoint_truncate_result": db_info["wal_checkpoint_truncate"],
            "page_size": storage["page_size"],
            "page_count": storage["page_count"],
            "user_version": storage["user_version"],
            "header_file_format_write_version": storage[
                "header_file_format_write_version"
            ],
            "header_file_format_read_version": storage[
                "header_file_format_read_version"
            ],
            "row_counts": {t: len(tables[t]) for t in TABLES},
            "schema_objects": [
                {"type": o["type"], "name": o["name"], "tbl_name": o["tbl_name"]}
                for o in objects
            ],
            "schema_sql_reference": "../schema.sql",
            "enum_storage": storage["enum_storage"],
            "storage_types": storage["typeof"],
            "ids": db_info["ids"],
            "titles": titles,
            "episodes": episodes,
            "download_jobs": jobs,
            "seasons": [
                {"id": s["id"], "title_id": s["title_id"], "number": s["number"]}
                for s in tables["seasons"]
            ],
            "sources": [
                {
                    "id": s["id"],
                    "title_id": s["title_id"],
                    "base_url": s["base_url"],
                    "host": s["host"],
                    "quality": s["quality"],
                    "is_preferred": bool(s["is_preferred"]),
                }
                for s in tables["sources"]
            ],
        },
        "config": {
            "files": {
                "settings-legacy.json": SETTINGS_LEGACY,
                "dotEnv-legacy.txt": {
                    "CIRCLEFLIX_LIBRARY": LIBRARY_DOTENV_B,
                    "CIRCLEFLIX_TMDB_API_KEY": (
                        "<synthetic fake -- see dotEnv-legacy.txt>"
                    ),
                },
            },
            "precedence": "init > OS env > .env > settings.json > defaults",
            "effective": {
                "library_path": {
                    "value": LIBRARY_DOTENV_B,
                    "source": "dotenv",
                    "shadowed_settings_value": LIBRARY_SETTINGS_A,
                },
                "player": {"value": LEGACY_PLAYER, "source": "settings_json"},
                "port": {"value": LEGACY_PORT, "source": "settings_json"},
                "tmdb_api_key": {
                    "value": FAKE_TMDB_KEY,
                    "source": "dotenv",
                    "synthetic": True,
                    "sha256": FAKE_TMDB_KEY_SHA256,
                    "note": (
                        "Synthetic fake, not a real credential. Go tests "
                        "assert it round-trips into config and is never "
                        "printed by APIs; do not log the value in test "
                        "output."
                    ),
                },
            },
        },
        "malformed": {
            "file": "malformed-settings.json",
            "expect": "startup_fails_closed",
            "python_error_type": malformed["error_type"],
            "python_error": malformed["error"].splitlines()[0]
            if malformed.get("error")
            else "",
            "note": (
                "Python Settings() raises on unreadable settings.json "
                "(config.py:262-264). Go migration/startup must fail "
                "closed on this file, never silently ignore it."
            ),
        },
        "seed_cross_reference": "../seed-rows.json",
    }
    (OUT_DIR / "expected.json").write_text(
        json.dumps(expected, indent=2) + "\n", encoding="utf-8"
    )

    # Leak sweeps: no host paths anywhere; fake key only where allowed.
    host_marker = "/" + "home" + "/" + Path.home().name
    for name in (
        "expected.json",
        "settings-legacy.json",
        "dotEnv-legacy.txt",
        "malformed-settings.json",
    ):
        text = (OUT_DIR / name).read_text(encoding="utf-8")
        assert host_marker not in text, f"host path leak in {name}"
    assert host_marker.encode() not in db_path.read_bytes(), "host path in DB"
    for name in ("settings-legacy.json", "malformed-settings.json"):
        assert FAKE_TMDB_KEY not in (OUT_DIR / name).read_text("utf-8"), name
    assert FAKE_TMDB_KEY.encode() not in db_path.read_bytes(), "fake key in DB"

    print(f"db_sha256={hashlib.sha256(db_path.read_bytes()).hexdigest()}")
    print(f"db_bytes={db_path.stat().st_size}")
    print(f"rows={expected['db']['row_counts']}")
    print(
        f"library_effective={probe['library_path']} player={probe['player']} "
        f"port={probe['port']} tmdb_sha256={probe['tmdb_api_key_sha256'][:12]}..."
    )
    print(f"malformed_error={malformed['error_type']}")
    print(
        "wrote circleflix-legacy.db settings-legacy.json dotEnv-legacy.txt "
        "malformed-settings.json expected.json"
    )


if __name__ == "__main__":
    main()
