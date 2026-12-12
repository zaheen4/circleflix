"""Backend quirk-backlog fixes (2026-12-12): start-failure auto-retry,
cache bounds + single-flight, streamed poster caps, resolver helpers.

All offline: fake aria2 clients / httpx.MockTransport only.
"""

import asyncio
from datetime import datetime, timedelta, timezone
from types import SimpleNamespace

import httpx
import pytest

from app.config import Settings
from app.db import init_db, open_session, reset_engine
from app.downloads.worker import DownloadWorker
from app.models import DownloadJob
from app.scraper import posts as posts_module
from app.scraper import resolver
from app.scraper.posts import fetch_poster_bytes, search_posts
from app.scraper.resolver import INDEX_ROOTS, fetch_index_roots
from test_downloads import _seed, _seed_job


# --------------------------------------------------------- start failures

class _FailingStartClient:
    """Worker client whose add_uri always raises the configured error."""

    def __init__(self, exc):
        self.exc = exc
        self.running = True
        self.add_calls = 0

    async def add_uri(self, url, dest_dir, filename, extra_options=None):
        self.add_calls += 1
        raise self.exc

    async def change_global_option(self, options):
        return None

    async def stop(self):
        self.running = False


def _start_harness(tmp_path, exc, *, attempts=0):
    settings = Settings(
        db_path=tmp_path / "test.db",
        library_path=tmp_path / "library",
        pause_on_low_battery=False,
    )
    init_db(settings)
    title_id, episode_id = _seed(settings)
    job_id = _seed_job(
        settings, episode_id, title_id, dest_path=str(tmp_path / "ep.mkv")
    )
    if attempts:
        session = open_session(settings)
        try:
            job = session.get(DownloadJob, job_id)
            job.attempts = attempts
            session.commit()
        finally:
            session.close()
    clock = {"now": datetime(2026, 12, 12, 12, 0, 0, tzinfo=timezone.utc)}
    worker = DownloadWorker(
        settings,
        client=_FailingStartClient(exc),
        battery_reader=lambda: (90, False),
        disk_usage_fn=lambda path: SimpleNamespace(free=10**15),
        poll_interval=0.01,
        limits_path=tmp_path / "download-limits.json",
        now_fn=lambda: clock["now"],
    )
    return worker, settings, job_id, clock


def _read_job(settings, job_id):
    session = open_session(settings)
    try:
        job = session.get(DownloadJob, job_id)
        return SimpleNamespace(
            status=str(getattr(job.status, "value", job.status)),
            attempts=job.attempts,
            retry_at=job.retry_at,
            error=job.error,
        )
    finally:
        session.close()


def test_start_failure_connection_error_retries_with_backoff(tmp_path):
    """Empty-message ConnectError at add_uri: queued + attempts=1 +
    retry_at=now+30s (previously terminal error, attempts=0)."""
    worker, settings, job_id, clock = _start_harness(
        tmp_path, httpx.ConnectError("")
    )
    try:
        started = asyncio.run(worker._try_start(job_id))
        assert started is False
        job = _read_job(settings, job_id)
        assert job.status == "queued"
        assert job.attempts == 1
        retry_at = job.retry_at
        assert retry_at is not None
        naive = retry_at.replace(tzinfo=None) if retry_at.tzinfo else retry_at
        assert naive == clock["now"].replace(tzinfo=None) + timedelta(seconds=30)
        assert "failed to start download" in (job.error or "")
        assert job_id in worker._retry_waiting
    finally:
        reset_engine()


def test_start_failure_connection_error_text_retries(tmp_path):
    worker, settings, job_id, _clock = _start_harness(
        tmp_path, Exception("connection error: refused by peer")
    )
    try:
        assert asyncio.run(worker._try_start(job_id)) is False
        job = _read_job(settings, job_id)
        assert job.status == "queued"
        assert job.attempts == 1
        assert job.retry_at is not None
        assert job.retry_at.replace(tzinfo=None) > datetime(
            2026, 12, 12, 12, 0, 0
        )
    finally:
        reset_engine()


def test_start_failure_404_text_is_terminal_attempts_unchanged(tmp_path):
    worker, settings, job_id, _clock = _start_harness(
        tmp_path, Exception("HTTP 404 Not Found")
    )
    try:
        assert asyncio.run(worker._try_start(job_id)) is False
        job = _read_job(settings, job_id)
        assert job.status == "error"
        assert job.attempts == 0
        assert job.retry_at is None
        assert "404" in (job.error or "")
    finally:
        reset_engine()


def test_start_failures_exhaust_after_three_attempts(tmp_path):
    """attempts 2 -> start failure schedules retry #3 (queued, attempts=3);
    the next start failure is terminal with attempts pinned at 3."""
    worker, settings, job_id, clock = _start_harness(
        tmp_path, httpx.ConnectTimeout(""), attempts=2
    )
    try:
        assert asyncio.run(worker._try_start(job_id)) is False
        job = _read_job(settings, job_id)
        assert job.status == "queued"
        assert job.attempts == 3
        assert job.retry_at is not None

        # Advance past the backoff so the retry gate lets it start again.
        clock["now"] = clock["now"] + timedelta(seconds=601)
        assert asyncio.run(worker._try_start(job_id)) is False
        job = _read_job(settings, job_id)
        assert job.status == "error"
        assert job.attempts == 3
        assert job.retry_at is None
    finally:
        reset_engine()


# ------------------------------------------------------------- cache cap

def test_search_cache_capped_at_256_entries():
    """257 distinct queries leave at most 256 cached entries, evicting
    the oldest by timestamp."""
    calls = []

    def handler(request):
        calls.append(request.url.params.get("searchTerm"))
        return httpx.Response(200, json={"posts": []})

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            for i in range(257):
                await search_posts(f"query-{i}", client=client)

    asyncio.run(run())
    assert len(calls) == 257
    assert len(posts_module._search_cache) <= 256
    assert "query-0" not in posts_module._search_cache
    assert "query-256" in posts_module._search_cache


def test_concurrent_same_query_searches_share_one_upstream_fetch():
    """Single-flight: 5 concurrent identical searches -> 1 upstream hit."""
    calls = {"count": 0}

    async def handler(request):
        calls["count"] += 1
        await asyncio.sleep(0.05)
        return httpx.Response(
            200,
            json={
                "posts": [
                    {
                        "id": 1,
                        "name": "Delayed Movie",
                        "year": "2020",
                        "type": "singleVideo",
                        "image": "delayed.jpg",
                    }
                ]
            },
        )

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await asyncio.gather(
                *(search_posts("delayed movie", client=client) for _ in range(5))
            )

    results = asyncio.run(run())
    assert calls["count"] == 1
    assert all(len(r) == 1 and r[0].name == "Delayed Movie" for r in results)


def test_concurrent_index_roots_share_one_upstream_fetch():
    """Single-flight for the index tree/roots TTL cache."""
    calls = {"count": 0}

    async def handler(request):
        calls["count"] += 1
        await asyncio.sleep(0.05)
        return httpx.Response(
            200,
            json={
                "indexLinks": [
                    {"name": "Movies", "link": "", "children": [
                        {"name": "Hindi Movies",
                         "link": "http://ftp.example/Hindi%20Movies/"},
                    ]},
                ]
            },
        )

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await asyncio.gather(
                *(fetch_index_roots(client=client) for _ in range(5))
            )

    results = asyncio.run(run())
    assert calls["count"] == 1
    assert all(len(r) == 1 and r[0].name == "Hindi Movies" for r in results)


# ------------------------------------------------------- streamed posters

def _chunked_handler(total_chunks, chunk_size, counter, *, content_type="image/jpeg"):
    async def gen():
        for _ in range(total_chunks):
            counter["yielded"] += 1
            yield b"x" * chunk_size

    def handler(request):
        return httpx.Response(
            200, content=gen(), headers={"content-type": content_type}
        )

    return handler


def test_fetch_poster_bytes_streams_and_aborts_early_over_cap():
    """Oversized streamed poster -> None, and the generator is abandoned
    before its last chunk (early abort, no full buffering)."""
    counter = {"yielded": 0}
    # 20 chunks x 400_000 = 8MB; cap crossed at chunk 13 (5.2MB).
    handler = _chunked_handler(20, 400_000, counter)

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await fetch_poster_bytes("big.jpg", client=client)

    assert asyncio.run(run()) is None
    assert 0 < counter["yielded"] < 20


def test_fetch_poster_bytes_small_stream_returns_bytes():
    counter = {"yielded": 0}
    handler = _chunked_handler(3, 100, counter)

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await fetch_poster_bytes("ok.jpg", client=client)

    assert asyncio.run(run()) == b"x" * 300
    assert counter["yielded"] == 3


def test_download_image_streams_and_aborts_early_over_cap(tmp_path):
    from app.metadata.matcher import _download_image

    counter = {"yielded": 0}
    handler = _chunked_handler(20, 400_000, counter)
    dest = tmp_path / "posters" / "big.jpg"

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await _download_image(
                "https://img.example/big.jpg", dest, client
            )

    assert asyncio.run(run()) is None
    assert 0 < counter["yielded"] < 20
    assert not dest.exists()


def test_download_image_small_stream_writes_bytes(tmp_path):
    from app.metadata.matcher import _download_image

    counter = {"yielded": 0}
    handler = _chunked_handler(3, 50, counter)
    dest = tmp_path / "posters" / "ok.jpg"

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await _download_image(
                "https://img.example/ok.jpg", dest, client
            )

    assert asyncio.run(run()) == dest
    assert dest.read_bytes() == b"x" * 150


# ------------------------------------------------------------- resolver

def test_ensure_trailing_slash_strips_query_and_fragment():
    helper = resolver._ensure_trailing_slash
    assert (
        helper("http://ftp.example/FILE/Movies?x=1#frag")
        == "http://ftp.example/FILE/Movies/"
    )
    assert (
        helper("http://ftp.example/FILE/Movies/?x=1")
        == "http://ftp.example/FILE/Movies/"
    )
    assert helper("http://ftp.example/FILE/Movies") == (
        "http://ftp.example/FILE/Movies/"
    )
    result = helper("http://ftp.example/FILE/Movies?season=1")
    assert "//" not in result.split("://", 1)[1].replace("FILE/Movies/", "")
    assert "/?season=1/" not in result


def test_fetch_index_roots_programming_error_falls_back():
    """A non-transport programming error still degrades to the embedded
    fallback (and is logged at warning with exc_info)."""

    def handler(request):
        raise RuntimeError("programming boom")

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await fetch_index_roots(client=client)

    assert asyncio.run(run()) == list(INDEX_ROOTS)


def test_fetch_index_roots_http_error_falls_back():
    def handler(request):
        raise httpx.ConnectError("offline", request=request)

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await fetch_index_roots(client=client)

    assert asyncio.run(run()) == list(INDEX_ROOTS)


# ------------------------------------------------- posters_dir single source

def test_settings_posters_dir_property():
    from app.config import PROJECT_ROOT

    assert Settings().posters_dir == PROJECT_ROOT / "data" / "posters"


# ------------------------------------------------------------- year ranking

def _show(show_id, premiered):
    return {
        "id": show_id,
        "name": "Echo",
        "premiered": premiered,
        "image": None,
        "summary": None,
        "externals": {},
    }


def test_find_candidates_exact_year_ranks_first():
    """Same-name TVmaze shows 2015 vs 2024; query year 2024 -> 2024 first,
    stable within the exact-year group."""
    payload = [
        {"show": _show(1, "2015-06-24")},
        {"show": _show(2, "2024-01-01")},
        {"show": {**_show(3, "2024-03-03"), "name": "Echoes"}},
    ]

    def handler(request):
        return httpx.Response(200, json=payload)

    async def run():
        from app.metadata.matcher import find_candidates

        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await find_candidates(
                "Echo",
                2024,
                kind="tv",
                client=client,
                settings=Settings(tmdb_api_key=""),
                retry_delay=0,
            )

    candidates = asyncio.run(run())
    assert [c.external_id for c in candidates] == [2, 3, 1]


# ------------------------------------------------------- TMDB fallback flow

def _fallback_handler(*, tmdb_ok=True, tvmaze_mode="raise"):
    def handler(request):
        if request.url.host == "api.tvmaze.com":
            if tvmaze_mode == "raise":
                return httpx.Response(500, text="tvmaze boom")
            return httpx.Response(200, json=[])
        if request.url.host == "api.themoviedb.org":
            if tmdb_ok:
                return httpx.Response(
                    200,
                    json={
                        "results": [
                            {
                                "id": 99,
                                "name": "Fallback Show",
                                "first_air_date": "2020-01-01",
                                "poster_path": None,
                                "backdrop_path": None,
                                "overview": "Via TMDB.",
                            }
                        ]
                    },
                )
            return httpx.Response(500, text="tmdb boom")
        return httpx.Response(404)

    return handler


def test_find_candidates_tvmaze_down_tmdb_results_returned():
    from app.metadata.matcher import find_candidates

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(_fallback_handler())
        ) as client:
            return await find_candidates(
                "Fallback Show",
                2020,
                kind="tv",
                client=client,
                settings=Settings(tmdb_api_key="k"),
                retry_delay=0,
            )

    candidates = asyncio.run(run())
    assert [(c.external_source, c.external_id) for c in candidates] == [
        ("tmdb", 99)
    ]


def test_find_candidates_both_down_raises_metadata_unavailable():
    from app.metadata.matcher import MetadataUnavailable, find_candidates

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(_fallback_handler(tmdb_ok=False))
        ) as client:
            return await find_candidates(
                "Fallback Show",
                2020,
                kind="tv",
                client=client,
                settings=Settings(tmdb_api_key="k"),
                retry_delay=0,
            )

    with pytest.raises(MetadataUnavailable):
        asyncio.run(run())


def test_find_candidates_both_empty_returns_empty_list():
    """Pin actual semantics: TVmaze *empty success* (no error) + TMDB
    empty -> [] returned, NOT MetadataUnavailable."""
    from app.metadata.matcher import find_candidates

    def handler(request):
        if request.url.host == "api.tvmaze.com":
            return httpx.Response(200, json=[])
        return httpx.Response(200, json={"results": []})

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await find_candidates(
                "Nothing",
                2020,
                kind="tv",
                client=client,
                settings=Settings(tmdb_api_key="k"),
                retry_delay=0,
            )

    assert asyncio.run(run()) == []


# ------------------------------------------------- poster preserve on failure

def test_apply_metadata_preserves_existing_poster_on_redownload_failure(tmp_path):
    from app.db import get_session_factory
    from app.metadata.matcher import MetadataCandidate, apply_metadata
    from app.models import Title, TitleKind

    settings = Settings(
        db_path=tmp_path / "test.db", library_path=tmp_path / "library"
    )
    init_db(settings)
    session = get_session_factory(settings)()
    try:
        title = Title(
            kind=TitleKind.TV,
            name="Mr. Robot",
            year=2015,
            poster_relpath="data/posters/tvmaze-999-old.jpg",
            backdrop_relpath="data/posters/tvmaze-999-old-backdrop.jpg",
        )
        session.add(title)
        session.commit()
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            poster_url="https://static.example/new-poster.jpg",
            overview="New overview.",
            backdrop_url="https://static.example/new-backdrop.jpg",
        )

        def handler(request):
            return httpx.Response(500, text="boom")

        async def run():
            async with httpx.AsyncClient(
                transport=httpx.MockTransport(handler)
            ) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        asyncio.run(run())
        assert title.tvmaze_id == 1871
        assert title.poster_relpath == "data/posters/tvmaze-999-old.jpg"
        assert title.backdrop_relpath == (
            "data/posters/tvmaze-999-old-backdrop.jpg"
        )
    finally:
        session.close()
        reset_engine()


# ------------------------------------------------------------ 429 handling

def test_tvmaze_429_honours_retry_after_header(monkeypatch):
    from app.metadata import tvmaze as tvmaze_module
    from app.metadata.tvmaze import tvmaze_search

    sleeps = []

    async def fake_sleep(delay):
        sleeps.append(delay)

    monkeypatch.setattr(tvmaze_module.asyncio, "sleep", fake_sleep)
    calls = {"count": 0}

    def handler(request):
        calls["count"] += 1
        if calls["count"] == 1:
            return httpx.Response(
                429, headers={"Retry-After": "7"}, json={"message": "slow down"}
            )
        return httpx.Response(
            200,
            json=[{"show": {**_show(5, "2021-01-01"), "name": "Later Show"}}],
        )

    async def run():
        async with httpx.AsyncClient(
            transport=httpx.MockTransport(handler)
        ) as client:
            return await tvmaze_search("later", client=client, retry_delay=0)

    candidates = asyncio.run(run())
    assert sleeps == [7.0]
    assert calls["count"] == 2
    assert candidates[0].external_id == 5
    assert candidates[0].name == "Later Show"


# ------------------------------------------------------- match collision

def _seed_library_title(name, source_url):
    from app.db import get_session_factory
    from app.models import Title, TitleKind

    session = get_session_factory()()
    try:
        title = Title(
            kind=TitleKind.MOVIE, name=name, year=2020, source_url=source_url
        )
        session.add(title)
        session.commit()
        session.refresh(title)
        return title.id
    finally:
        session.close()


def _noop_poster_fallbacks(monkeypatch):
    from app.api import library as library_api

    async def fake_search_fallback(session, title, posters_dir=None, **kw):
        return None, None

    async def fake_circleftp(session, title, posters_dir=None, **kw):
        return None

    monkeypatch.setattr(
        library_api, "ensure_poster_from_posts_search", fake_search_fallback
    )
    monkeypatch.setattr(library_api, "ensure_circleftp_poster", fake_circleftp)


TMDB_CANDIDATE = {
    "external_source": "tmdb",
    "external_id": 42,
    "name": "Shared Movie",
    "year": 2020,
    "poster_url": None,
    "overview": None,
    "backdrop_url": None,
}


def test_match_collision_second_title_409_first_unchanged(client, monkeypatch):
    _noop_poster_fallbacks(monkeypatch)
    first_id = _seed_library_title("First Holder", "http://ftp.example/a/")
    second_id = _seed_library_title("Second Title", "http://ftp.example/b/")

    r1 = client.post(
        f"/api/titles/{first_id}/match", json={"candidate": TMDB_CANDIDATE}
    )
    assert r1.status_code == 200, r1.text
    assert r1.json()["tmdb_id"] == 42

    r2 = client.post(
        f"/api/titles/{second_id}/match", json={"candidate": TMDB_CANDIDATE}
    )
    assert r2.status_code == 409, r2.text
    detail = r2.json()["detail"]
    assert "already in your library as" in detail
    # The holder was renamed to the candidate name by its own match.
    assert "Shared Movie" in detail

    second = client.get(f"/api/titles/{second_id}").json()
    assert second["tmdb_id"] is None
    first = client.get(f"/api/titles/{first_id}").json()
    assert first["tmdb_id"] == 42


def test_match_same_title_same_candidate_is_not_a_collision(client, monkeypatch):
    _noop_poster_fallbacks(monkeypatch)
    title_id = _seed_library_title("Solo Holder", "http://ftp.example/a/")
    payload = {"candidate": TMDB_CANDIDATE}
    assert client.post(f"/api/titles/{title_id}/match", json=payload).status_code == 200
    again = client.post(f"/api/titles/{title_id}/match", json=payload)
    assert again.status_code == 200, again.text
    assert again.json()["tmdb_id"] == 42


# ------------------------------------------------- import token scoping

def test_import_suggestions_ignore_full_parent_path_tokens(tmp_path):
    """Tokens come from filename + parent directory NAME only: a title
    matching only the username/home segments of the absolute parent path
    must NOT be suggested; a filename token match still is."""
    from pathlib import Path

    from app.api.imports import _movie_suggestions
    from app.db import get_session_factory
    from app.models import Episode, Title, TitleKind

    settings = Settings(
        db_path=tmp_path / "test.db", library_path=tmp_path / "library"
    )
    init_db(settings)
    session = get_session_factory(settings)()
    try:
        for name in ("Eyepatch", "Clip"):
            title = Title(kind=TitleKind.MOVIE, name=name, year=None)
            session.add(title)
            session.flush()
            session.add(
                Episode(
                    title_id=title.id,
                    season_number=1,
                    number=1,
                    name=name,
                    filename=f"{name}.mkv",
                )
            )
        session.commit()

        path = Path("/home/eyepatch/Downloads/clip.mkv")
        suggestions = _movie_suggestions(session, path)
        titles = [s.title_name for s in suggestions]
        assert titles == ["Clip"]  # filename hit only; "Eyepatch" (username
        # token from the full absolute parent) is not inflated in.
    finally:
        session.close()
        reset_engine()


# ------------------------------------------------- stripped source_url (add)

def test_add_title_resolves_stripped_source_url(client, monkeypatch):
    from app.api import library as library_api
    from app.scraper.listing import DirEntry
    from app.scraper.resolver import SourceFolder

    _noop_poster_fallbacks(monkeypatch)
    seen = {}
    base_url = "http://ftp5.circleftp.net/FILE/English%20Movies/"
    folders = [
        SourceFolder(
            base_url=base_url,
            host="ftp5.circleftp.net",
            kind_guess="movie",
            entries=[
                DirEntry(
                    name="Some.Movie.2020.1080p.mkv",
                    url=base_url + "Some.Movie.2020.1080p.mkv",
                    size_bytes=1000,
                    is_dir=False,
                )
            ],
        )
    ]

    async def fake_resolve(url, client=None):
        seen["url"] = url
        return folders

    monkeypatch.setattr(library_api, "resolve_source_url", fake_resolve)
    r = client.post(
        "/api/titles",
        json={"source_url": "  http://ftp5.circleftp.net/FILE/English%20Movies/  "},
    )
    assert r.status_code == 201, r.text
    assert seen["url"] == "http://ftp5.circleftp.net/FILE/English%20Movies/"
    assert r.json()["source_url"] == seen["url"]
