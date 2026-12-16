"""Phase-6 parity capture: Python goldens for endpoints beyond Phase 0.

Run (from the worktree root):

    PYTHONPATH=<worktree>/backend \
    <main-checkout>/.venv/bin/python testdata/parity/capture_phase6.py

Writes phase6-goldens.json in this directory. capture.py (Phase 0) is
untouched and remains byte-stable; this script reuses its conventions
(in-process TestClient, temp DBs, pinned timestamps) and additionally
exports build_seed(), which audit_phase6.py imports to preseed both
live servers identically.

Hermetic state: ~/.cache/agent-tmp/opencode/go-phase6-qa/ (override
PARITY_QA_DIR). Fake transports are monkeypatched collaborators
(resolver, TVmaze, posts search, update-check fetcher) exactly as in
backend/tests — no network. The subtitle clip is generated once with
ffmpeg lavfi into the QA tmp tree (never committed).
"""

import json
import os
import shutil
import sqlite3
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

OUT_DIR = Path(__file__).resolve().parent
BACKEND_DIR = OUT_DIR.parents[1] / "backend"
QA_ROOT = Path(
    os.environ.get(
        "PARITY_QA_DIR",
        str(Path.home() / ".cache" / "agent-tmp" / "opencode" / "go-phase6-qa"),
    )
)
CLIP_SRT = (
    "1\n00:00:00,000 --> 00:00:01,000\nHello spike subtitles\n\n"
    "2\n00:00:01,000 --> 00:00:02,000\nSecond line\n"
)

FAKE_TMDB_KEY = "parity-fake-tmdb-key-not-a-real-secret-0000000000"

TV_CREATED = datetime(2026, 1, 1, 12, 0, 0, tzinfo=timezone.utc)
MOVIE_CREATED = datetime(2026, 1, 3, 12, 0, 0, tzinfo=timezone.utc)
DELETE_CREATED = datetime(2026, 1, 4, 12, 0, 0, tzinfo=timezone.utc)
ENRICH_CREATED = datetime(2026, 1, 5, 12, 0, 0, tzinfo=timezone.utc)
WATCHED_AT = datetime(2026, 1, 2, 12, 0, 0, tzinfo=timezone.utc)
JOB_CREATED = datetime(2026, 1, 4, 12, 0, 0, tzinfo=timezone.utc)

# Headless pick: tests must not see a display server.
os.environ.pop("DISPLAY", None)
os.environ.pop("WAYLAND_DISPLAY", None)


def _clip_path() -> Path:
    clip = QA_ROOT / "clips" / "e_h264_aac_subs.mkv"
    if clip.is_file() and clip.stat().st_size > 0:
        return clip
    clip.parent.mkdir(parents=True, exist_ok=True)
    srt = clip.parent / "subs.srt"
    srt.write_text(CLIP_SRT, encoding="utf-8")
    lavfi_v = "testsrc2=size=320x180:rate=10:duration=2"
    lavfi_a = "sine=frequency=440:sample_rate=48000:duration=2"
    src = clip.parent / "base.mkv"
    subprocess.run(
        [
            "ffmpeg",
            "-y",
            "-hide_banner",
            "-loglevel",
            "error",
            "-f",
            "lavfi",
            "-i",
            lavfi_v,
            "-f",
            "lavfi",
            "-i",
            lavfi_a,
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-pix_fmt",
            "yuv420p",
            "-c:a",
            "aac",
            "-b:a",
            "64k",
            "-shortest",
            str(src),
        ],
        check=True,
        capture_output=True,
        timeout=60,
    )
    subprocess.run(
        [
            "ffmpeg",
            "-y",
            "-hide_banner",
            "-loglevel",
            "error",
            "-i",
            str(src),
            "-i",
            str(srt),
            "-map",
            "0:v:0",
            "-map",
            "0:a:0",
            "-map",
            "1:0",
            "-c:v",
            "copy",
            "-c:a",
            "copy",
            "-c:s",
            "srt",
            "-metadata:s:s:0",
            "language=eng",
            "-metadata:s:s:0",
            "title=English spike",
            str(clip),
        ],
        check=True,
        capture_output=True,
        timeout=60,
    )
    return clip


def build_seed(root: Path) -> dict:
    """Create (root/config, root/state, root/library, root/home, db.sqlite).

    Deterministic rows; ids fixed by insertion order. Returns ids plus
    paths. DB is published via checkpoint+backup so a plain file copy
    is a consistent single-file DB for either server."""
    from app.config import Settings
    from app.db import get_session_factory, init_db, reset_engine
    from app.models import (
        DownloadJob,
        DownloadJobStatus,
        Episode,
        EpisodeStatus,
        Season,
        Source,
        Title,
        TitleKind,
    )

    root = Path(root)
    if root.exists():
        shutil.rmtree(root)
    for sub in ("config", "state", "library", "home", "home/scan-src"):
        (root / sub).mkdir(parents=True, exist_ok=True)
    os.environ["CIRCLEFLIX_CONFIG_DIR"] = str(root / "config")
    os.environ["CIRCLEFLIX_STATE_DIR"] = str(root / "state")
    for var in (
        "CIRCLEFLIX_LIBRARY",
        "CIRCLEFLIX_PLAYER",
        "CIRCLEFLIX_PORT",
        "CIRCLEFLIX_TMDB_API_KEY",
        "TMDB_API_KEY",
    ):
        os.environ.pop(var, None)

    clip_bytes = _clip_path().read_bytes()
    clip_size = len(clip_bytes)
    library = root / "library"

    settings = Settings(
        _env_file=None,
        db_path=root / "work.db",
        library_path=library,
        state_dir=root / "state",
        config_dir=root / "config",
        port=18765,
        player="none",
        tmdb_api_key=None,
        update_check_enabled=False,
    )
    init_db(settings)
    session = get_session_factory()()

    def dest(tv_dir, filename):
        return library / tv_dir / filename

    tv = Title(
        kind=TitleKind.TV,
        name="Audit Show",
        year=2026,
        synopsis="Audit fixture series.",
        genres=["Drama"],
        rating=8.0,
        tvmaze_id=555001,
        source_url="https://example.invalid/audit-show",
        created_at=TV_CREATED,
    )
    session.add(tv)
    session.flush()
    session.add(Season(title_id=tv.id, number=1))
    session.add(
        Source(
            title_id=tv.id,
            base_url="https://example.invalid/audit-show/",
            host="example.invalid",
            quality="1080p",
            is_preferred=True,
        )
    )
    ep1_dest = dest("TV/Audit Show (2026)/Season 01", "audit.s01e01.mkv")
    ep1 = Episode(
        title_id=tv.id,
        season_number=1,
        number=1,
        name="Audit Pilot",
        airdate="2026-01-01",
        filename="audit.s01e01.mkv",
        file_url="https://example.invalid/audit-show/audit.s01e01.mkv",
        size_bytes=clip_size,
        quality="1080p",
        host="example.invalid",
        status=EpisodeStatus.DOWNLOADED,
        watched_at=WATCHED_AT,
        progress_seconds=2700,
        runtime_seconds=3600,
    )
    ep2 = Episode(
        title_id=tv.id,
        season_number=1,
        number=2,
        name="Audit Second",
        airdate="2026-01-08",
        filename="audit.s01e02.mkv",
        file_url="https://example.invalid/audit-show/audit.s01e02.mkv",
        size_bytes=7200000,
        quality="1080p",
        host="example.invalid",
        status=EpisodeStatus.AVAILABLE,
        progress_seconds=0,
        runtime_seconds=3600,
    )
    ep3_dest = dest("TV/Audit Show (2026)/Season 01", "audit.s01e03.mkv")
    ep3 = Episode(
        title_id=tv.id,
        season_number=1,
        number=3,
        name="Audit Third",
        airdate="2026-01-15",
        filename="audit.s01e03.mkv",
        file_url="https://example.invalid/audit-show/audit.s01e03.mkv",
        size_bytes=5000,
        quality="1080p",
        host="example.invalid",
        status=EpisodeStatus.DOWNLOADED,
        progress_seconds=0,
        runtime_seconds=3600,
    )
    session.add_all([ep1, ep2, ep3])
    session.flush()

    movie = Title(
        kind=TitleKind.MOVIE,
        name="Audit Movie",
        year=2025,
        synopsis="Audit fixture film.",
        genres=["Comedy"],
        rating=7.25,
        tmdb_id=555002,
        source_url="https://example.invalid/audit-movie",
        created_at=MOVIE_CREATED,
    )
    session.add(movie)
    session.flush()
    session.add(Season(title_id=movie.id, number=1))
    movie_dest = dest("Movies/Audit Movie (2025)", "Audit.Movie.2025.1080p.mkv")
    mep = Episode(
        title_id=movie.id,
        season_number=1,
        number=1,
        name="Audit Movie",
        airdate="2025-06-01",
        filename="Audit.Movie.2025.1080p.mkv",
        file_url="https://example.invalid/audit-movie/Audit.Movie.2025.1080p.mkv",
        size_bytes=clip_size,
        quality="1080p",
        host="example.invalid",
        status=EpisodeStatus.DOWNLOADED,
        progress_seconds=0,
        runtime_seconds=5400,
    )
    session.add(mep)
    session.flush()

    dele = Title(
        kind=TitleKind.TV,
        name="Delete Show",
        year=2024,
        genres=[],
        source_url="https://example.invalid/delete-show",
        created_at=DELETE_CREATED,
    )
    session.add(dele)
    session.flush()
    session.add(Season(title_id=dele.id, number=1))
    dep = Episode(
        title_id=dele.id,
        season_number=1,
        number=1,
        name="Delete Ep",
        filename="delete.s01e01.mkv",
        file_url="https://example.invalid/delete-show/delete.s01e01.mkv",
        size_bytes=1000,
        status=EpisodeStatus.AVAILABLE,
    )
    session.add(dep)
    session.flush()

    enrich = Title(
        kind=TitleKind.TV,
        name="Enrich Show",
        year=2023,
        genres=[],
        tvmaze_id=555003,
        source_url="https://example.invalid/enrich-show",
        created_at=ENRICH_CREATED,
    )
    session.add(enrich)
    session.flush()
    session.add(Season(title_id=enrich.id, number=1))
    eep1 = Episode(
        title_id=enrich.id,
        season_number=1,
        number=1,
        name="enrich1",
        filename="enrich.s01e01.mkv",
        file_url="https://example.invalid/enrich-show/enrich.s01e01.mkv",
        size_bytes=1000,
        status=EpisodeStatus.AVAILABLE,
    )
    eep2 = Episode(
        title_id=enrich.id,
        season_number=1,
        number=2,
        name="enrich2",
        filename="enrich.s01e02.mkv",
        file_url="https://example.invalid/enrich-show/enrich.s01e02.mkv",
        size_bytes=1000,
        status=EpisodeStatus.AVAILABLE,
    )
    session.add_all([eep1, eep2])
    session.flush()

    job1 = DownloadJob(
        episode_id=ep1.id,
        title_id=tv.id,
        url=ep1.file_url,
        dest_path=str(ep1_dest),
        aria2_gid="parity-gid-ep1",
        status=DownloadJobStatus.COMPLETE,
        bytes_downloaded=clip_size,
        total_bytes=clip_size,
        created_at=JOB_CREATED,
        updated_at=JOB_CREATED,
    )
    job2 = DownloadJob(
        episode_id=mep.id,
        title_id=movie.id,
        url=mep.file_url,
        dest_path=str(movie_dest),
        aria2_gid="parity-gid-movie",
        status=DownloadJobStatus.COMPLETE,
        bytes_downloaded=clip_size,
        total_bytes=clip_size,
        created_at=JOB_CREATED,
        updated_at=JOB_CREATED,
    )
    session.add_all([job1, job2])
    session.commit()
    ids = {
        "tv_title_id": tv.id,
        "movie_title_id": movie.id,
        "delete_title_id": dele.id,
        "enrich_title_id": enrich.id,
        "tv_ep1_id": ep1.id,
        "tv_ep2_id": ep2.id,
        "tv_ep3_id": ep3.id,
        "movie_ep_id": mep.id,
        "delete_ep_id": dep.id,
        "enrich_ep1_id": eep1.id,
        "enrich_ep2_id": eep2.id,
        "job1_id": job1.id,
        "job2_id": job2.id,
        "clip_size": clip_size,
    }
    session.close()
    reset_engine()

    # Publish single-file DB via checkpoint + backup API.
    src = sqlite3.connect(str(root / "work.db"))
    try:
        assert src.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()[0] == 0
        dst = sqlite3.connect(str(root / "db.sqlite"))
        try:
            src.backup(dst)
            assert dst.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
        finally:
            dst.close()
    finally:
        src.close()
    (root / "work.db").unlink(missing_ok=True)
    for suffix in ("-wal", "-shm"):
        (root / f"work.db{suffix}").unlink(missing_ok=True)

    for path, data in (
        (ep1_dest, clip_bytes),
        (movie_dest, clip_bytes),
        (ep3_dest, b"x" * 5000),
    ):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
    scan = root / "home" / "scan-src"
    (scan / "Audit.Show.S01E02.1080p.mkv").write_bytes(clip_bytes)
    (scan / "Random.Movie.2025.mkv").write_bytes(b"y" * 1234)
    return ids


def _norm(value, root: Path, *, ts=False):
    if isinstance(value, str):
        value = value.replace(str(root), "<ROOT>")
        return value
    if isinstance(value, list):
        return [_norm(v, root, ts=ts) for v in value]
    if isinstance(value, dict):
        out = {}
        for k, v in value.items():
            if (
                ts
                and k in ("created_at", "updated_at", "watched_at", "checked_at")
                and v is not None
            ):
                out[k] = "<TS>"
            elif k == "current_version":
                out[k] = "<VERSION>"
            elif k == "free_bytes" and isinstance(v, int):
                out[k] = "<VOLATILE>"
            elif k == "stream_cache_max_bytes" and isinstance(v, int):
                out[k] = "<VOLATILE>"
            elif k == "total_bytes" and isinstance(v, int) and v > 10**11:
                out[k] = "<VOLATILE>"
            else:
                out[k] = _norm(v, root, ts=ts)
        return out
    return value


def _client(root: Path):
    from fastapi.testclient import TestClient

    from app.config import Settings
    from app.db import get_session, get_session_factory, init_db, reset_engine
    from app.main import create_app

    os.environ["CIRCLEFLIX_CONFIG_DIR"] = str(root / "config")
    os.environ["CIRCLEFLIX_STATE_DIR"] = str(root / "state")
    settings = Settings(
        _env_file=None,
        db_path=root / "db.sqlite",
        library_path=root / "library",
        state_dir=root / "state",
        config_dir=root / "config",
        port=18765,
        player="none",
        tmdb_api_key=None,
        update_check_enabled=False,
    )
    init_db(settings)

    def override_get_session():
        session = get_session_factory()()
        try:
            yield session
        finally:
            session.close()

    app = create_app(settings)
    app.dependency_overrides[get_session] = override_get_session
    tc = TestClient(app)
    tc.__enter__()
    return tc, app, settings, reset_engine


def capture() -> dict:
    from app.api import library as library_api
    from app.scraper import posts as posts_module
    from app.scraper.listing import DirEntry
    from app.scraper.posts import PostSummary
    from app.scraper.resolver import SourceFolder

    cases = []
    golden_root_base = QA_ROOT / "goldens"

    def record(case_id, root, response, *, ts=False, note=None):
        try:
            body = response.json()
        except ValueError:
            body = {"_text_prefix": response.text[:200]}
        body = _norm(body, root, ts=ts)
        cases.append(
            {
                "id": case_id,
                "status": response.status_code,
                "body": body,
                **({"note": note} if note else {}),
            }
        )
        return body

    def fresh(name):
        root = golden_root_base / name
        ids = build_seed(root)
        client, app, settings, reset = _client(root)
        return root, ids, client, app, settings, reset

    def close(client, reset):
        client.__exit__(None, None, None)
        reset()

    # ---- read group on one seed
    root, ids, client, app, settings, reset = fresh("reads")
    try:
        record("home", root, client.get("/api/home"))
        record(
            "titles_filter_empty",
            root,
            client.get("/api/titles?filter="),
            note="Python: empty filter is invalid -> 400 (known Go deviation)",
        )
        record("titles_sort_bogus", root, client.get("/api/titles?sort=bogus"))
        record("title_unknown", root, client.get("/api/titles/9999"))
        record("episode_unknown", root, client.get("/api/episodes/9999"))
        record(
            "library_stats",
            root,
            client.get("/api/library/stats"),
            note="Includes ep3 derived-dest fallback bytes (Go known deviation)",
        )
        record("update_check_get", root, client.get("/api/settings/update-check"))
        record(
            "player_test_none",
            root,
            client.post("/api/settings/player/test", json={"mode": "none"}),
        )
        record(
            "settings_pick_headless",
            root,
            client.post("/api/settings/library/pick", json={}),
            note="DISPLAY/WAYLAND_DISPLAY unset in capture process",
        )
        record(
            "limits_put_invalid",
            root,
            client.put("/api/downloads/limits", json={"max_concurrent_downloads": 9}),
        )
        record(
            "tracks_ep1", root, client.get(f"/api/playback/{ids['tv_ep1_id']}/tracks")
        )
    finally:
        close(client, reset)

    # ---- title create: existing (duplicate guard, no network)
    root, ids, client, app, settings, reset = fresh("create-existing")
    try:
        record(
            "title_create_existing_200",
            root,
            client.post(
                "/api/titles", json={"source_url": "https://example.invalid/audit-show"}
            ),
        )
    finally:
        close(client, reset)

    # ---- title create: new via fake resolver
    root, ids, client, app, settings, reset = fresh("create-new")
    try:
        base_url = "https://example.invalid/new-show/"
        folders = [
            SourceFolder(
                base_url=base_url,
                host="example.invalid",
                kind_guess="tv",
                entries=[
                    DirEntry(
                        name="new.show.s01e01.1080p.mkv",
                        url=base_url + "new.show.s01e01.1080p.mkv",
                        size_bytes=1111,
                        is_dir=False,
                    ),
                    DirEntry(
                        name="new.show.s01e02.1080p.mkv",
                        url=base_url + "new.show.s01e02.1080p.mkv",
                        size_bytes=2222,
                        is_dir=False,
                    ),
                ],
            )
        ]

        async def fake_resolve(url, client=None, **kw):
            return folders

        orig = library_api.resolve_source_url
        library_api.resolve_source_url = fake_resolve
        try:
            record(
                "title_create_new_201",
                root,
                client.post("/api/titles", json={"source_url": base_url}),
                ts=True,
            )
        finally:
            library_api.resolve_source_url = orig
    finally:
        close(client, reset)

    # ---- title delete files=false
    root, ids, client, app, settings, reset = fresh("delete-nofiles")
    try:
        record(
            "title_delete_files_false",
            root,
            client.delete(f"/api/titles/{ids['delete_title_id']}"),
        )
        record(
            "title_delete_then_404",
            root,
            client.get(f"/api/titles/{ids['delete_title_id']}"),
        )
    finally:
        close(client, reset)

    # ---- title delete files=true (movie with in-library file)
    root, ids, client, app, settings, reset = fresh("delete-files")
    try:
        record(
            "title_delete_files_true",
            root,
            client.delete(f"/api/titles/{ids['movie_title_id']}?delete_files=true"),
        )
    finally:
        close(client, reset)

    # ---- episode PATCH remap
    root, ids, client, app, settings, reset = fresh("remap")
    try:
        record(
            "episode_patch_remap",
            root,
            client.patch(
                f"/api/episodes/{ids['tv_ep2_id']}",
                json={"season_number": 2, "number": 5},
            ),
        )
    finally:
        close(client, reset)

    # ---- delete-files watched scope (global): ep1 only
    root, ids, client, app, settings, reset = fresh("delfiles-watched")
    try:
        record(
            "delete_files_watched",
            root,
            client.post("/api/library/delete-files", json={"scope": "watched"}),
        )
    finally:
        close(client, reset)

    # ---- delete-files unwatched scope (title-scoped to movie)
    root, ids, client, app, settings, reset = fresh("delfiles-unwatched")
    try:
        record(
            "delete_files_unwatched_movie",
            root,
            client.post(
                "/api/library/delete-files",
                json={"scope": "unwatched", "title_id": ids["movie_title_id"]},
            ),
        )
    finally:
        close(client, reset)

    # ---- import scan + commit
    root, ids, client, app, settings, reset = fresh("import")
    try:
        home = root / "home"
        orig_home = library_api.__dict__.get("_home")
        from app.api import imports as imports_api

        orig = imports_api._home
        imports_api._home = lambda: home
        try:
            record(
                "import_scan",
                root,
                client.post("/api/import/scan", json={"path": "~/scan-src"}),
            )
            src = home / "scan-src" / "Audit.Show.S01E02.1080p.mkv"
            record(
                "import_commit_ep2",
                root,
                client.post(
                    "/api/import/commit",
                    json={
                        "items": [
                            {"src_path": str(src), "episode_id": ids["tv_ep2_id"]}
                        ]
                    },
                ),
            )
        finally:
            imports_api._home = orig
        record(
            "import_commit_episode_after",
            root,
            client.get(f"/api/episodes/{ids['tv_ep2_id']}"),
        )
    finally:
        close(client, reset)

    # ---- match (fake TVmaze episodes; poster search stubbed to nulls)
    root, ids, client, app, settings, reset = fresh("match")
    try:
        from app.metadata.matcher import EpisodeMeta

        async def fake_eps(show_id, client=None, **kw):
            return [EpisodeMeta(1, 1, "Matched Pilot", "2024-01-01", 3600, None, 601)]

        async def fake_poster_search(*a, **kw):
            return (None, None)

        orig_eps, orig_search = (
            library_api.tvmaze_episodes,
            library_api.ensure_poster_from_posts_search,
        )
        library_api.tvmaze_episodes = fake_eps
        library_api.ensure_poster_from_posts_search = fake_poster_search
        try:
            record(
                "title_match_tvmaze",
                root,
                client.post(
                    f"/api/titles/{ids['delete_title_id']}/match",
                    json={
                        "candidate": {
                            "external_source": "tvmaze",
                            "external_id": 555999,
                            "name": "Delete Show",
                            "year": 2024,
                            "poster_url": None,
                            "overview": "Matched overview.",
                            "backdrop_url": None,
                            "genres": ["Drama"],
                            "rating": 9.1,
                        }
                    },
                ),
            )
        finally:
            library_api.tvmaze_episodes = orig_eps
            library_api.ensure_poster_from_posts_search = orig_search
    finally:
        close(client, reset)

    # ---- enrich: 409 first, then scheduled with fake upstream
    root, ids, client, app, settings, reset = fresh("enrich")
    try:
        from app.metadata.matcher import EpisodeMeta, MetadataCandidate

        async def fake_show(show_id, client=None, **kw):
            return MetadataCandidate(
                external_source="tvmaze",
                external_id=int(show_id),
                name="Enrich Show",
                year=2023,
                genres=["Drama", "Sci-Fi"],
                rating=8.8,
            )

        async def fake_eps2(show_id, client=None, **kw):
            return [
                EpisodeMeta(
                    1,
                    1,
                    "Enriched One",
                    "2023-01-01",
                    2700,
                    "https://example.invalid/still.jpg",
                    701,
                ),
                EpisodeMeta(1, 2, "Enriched Two", "2023-01-08", 1800, None, 702),
            ]

        async def fake_thumb(url, external_id, client=None, **kw):
            return f"data/posters/ep-{external_id}.jpg"

        record(
            "enrich_no_tvmaze_409",
            root,
            client.post(f"/api/titles/{ids['delete_title_id']}/enrich"),
        )
        origs = (
            library_api.tvmaze_show,
            library_api.tvmaze_episodes,
            library_api.download_episode_thumb,
        )
        library_api.tvmaze_show = fake_show
        library_api.tvmaze_episodes = fake_eps2
        library_api.download_episode_thumb = fake_thumb
        try:
            record(
                "enrich_scheduled_202",
                root,
                client.post(f"/api/titles/{ids['enrich_title_id']}/enrich"),
            )
            detail = None
            deadline = time.monotonic() + 8
            while time.monotonic() < deadline:
                r = client.get(f"/api/titles/{ids['enrich_title_id']}")
                detail = _norm(r.json(), root, ts=True)
                if detail["metadata_complete"]:
                    break
                time.sleep(0.05)
            cases.append(
                {
                    "id": "enrich_completed_detail",
                    "status": 200,
                    "body": detail,
                    "note": "polled after enrich; fake thumb returns relpath without writing a file",
                }
            )
        finally:
            (
                library_api.tvmaze_show,
                library_api.tvmaze_episodes,
                library_api.download_episode_thumb,
            ) = origs
    finally:
        close(client, reset)

    # ---- poster-fallback (fake posts search)
    root, ids, client, app, settings, reset = fresh("poster")
    try:

        async def fake_search(query, client=None, **kw):
            return [
                PostSummary(
                    post_id=42,
                    name="Audit Movie",
                    year="2025",
                    type="singleVideo",
                    image_url="https://example.invalid/audit.jpg",
                    image_filename="audit.jpg",
                )
            ]

        async def fake_bytes(name, client=None, **kw):
            return b"\xff\xd8poster"

        async def fake_detail(post_id, client=None, **kw):
            return {"image": "audit.jpg"}

        origs = (
            posts_module.search_posts,
            posts_module.fetch_poster_bytes,
            posts_module.fetch_post_detail,
        )
        posts_module.search_posts = fake_search
        posts_module.fetch_poster_bytes = fake_bytes
        posts_module.fetch_post_detail = fake_detail
        try:
            record(
                "poster_fallback_movie",
                root,
                client.post(f"/api/titles/{ids['movie_title_id']}/poster-fallback"),
            )
        finally:
            (
                posts_module.search_posts,
                posts_module.fetch_poster_bytes,
                posts_module.fetch_post_detail,
            ) = origs
    finally:
        close(client, reset)

    # ---- update-check now (fake fetcher seam on app.state)
    root, ids, client, app, settings, reset = fresh("updatecheck")
    try:

        async def fake_fetcher():
            return {
                "latest_version": "9.9.9",
                "release_url": "https://example.invalid/releases/9.9.9",
            }

        app.state.update_check_fetcher = fake_fetcher
        record(
            "update_check_now_fake",
            root,
            client.post("/api/settings/update-check/now"),
            ts=True,
            note="fetcher seam: async callable returning {latest_version, release_url}; checked_at normalized",
        )
    finally:
        close(client, reset)

    return {
        "description": (
            "Python goldens for Phase-6 endpoints via in-process TestClient "
            "against seeded tmp DBs (build_seed in capture_phase6.py). "
            "Fake transports: resolver/TVmaze/posts/update-check fetcher "
            "monkeypatched at the same seams as backend/tests. <ROOT> is "
            "the per-case tmp root; <TS>/<VERSION> mark wall-clock fields."
        ),
        "cases": cases,
    }


def main() -> None:
    golden = capture()
    (OUT_DIR / "phase6-goldens.json").write_text(
        json.dumps(golden, indent=2) + "\n", encoding="utf-8"
    )
    text = (OUT_DIR / "phase6-goldens.json").read_text(encoding="utf-8")
    assert str(Path.home()) not in text, "host path leak"
    assert FAKE_TMDB_KEY not in text
    print(f"cases={len(golden['cases'])}")
    for c in golden["cases"]:
        print(c["id"], c["status"])
    print("wrote phase6-goldens.json")


if __name__ == "__main__":
    main()
