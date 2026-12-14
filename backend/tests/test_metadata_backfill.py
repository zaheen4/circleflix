"""Watch progress fraction, TMDB backdrop backfill for TV, and import
movie suggestions. Offline only (MockTransport; no live external requests)."""

import asyncio
from datetime import datetime, timezone
from pathlib import Path

import httpx
import pytest

from app.api import imports as imports_api
from app.config import Settings
from app.db import get_session_factory, init_db, reset_engine
from app.metadata.matcher import MetadataCandidate, apply_metadata
from app.metadata.tmdb import find_tmdb_id_by_external
from app.models import Episode, EpisodeStatus, Title, TitleKind
from app.schemas import TitleOut, watch_progress_fraction


def _watched():
    return datetime(2026, 1, 1, tzinfo=timezone.utc)


def _seed_mixed(session_factory):
    """Mixed TV (fraction 0.375), progress movie (0.5), zero-episode TV."""
    session = session_factory()
    try:
        mixed = Title(kind=TitleKind.TV, name="Mixed Show", year=2020, genres=["Drama"])
        movie = Title(
            kind=TitleKind.MOVIE, name="Progress Movie", year=2021, genres=["Drama"]
        )
        empty = Title(kind=TitleKind.TV, name="Empty Show", year=2022)
        session.add_all([mixed, movie, empty])
        session.flush()
        session.add_all(
            [
                Episode(
                    title_id=mixed.id,
                    season_number=1,
                    number=1,
                    name="e1",
                    status=EpisodeStatus.DOWNLOADED,
                    watched_at=_watched(),
                    progress_seconds=100,
                    runtime_seconds=3600,
                ),
                Episode(
                    title_id=mixed.id,
                    season_number=1,
                    number=2,
                    name="e2",
                    progress_seconds=1800,
                    runtime_seconds=3600,
                ),
                Episode(
                    title_id=mixed.id,
                    season_number=1,
                    number=3,
                    name="e3",
                    progress_seconds=0,
                    runtime_seconds=3600,
                ),
                Episode(
                    title_id=mixed.id,
                    season_number=1,
                    number=4,
                    name="e4",
                    progress_seconds=600,
                    runtime_seconds=None,
                ),
                Episode(
                    title_id=movie.id,
                    season_number=1,
                    number=1,
                    name="m1",
                    progress_seconds=900,
                    runtime_seconds=1800,
                ),
            ]
        )
        session.commit()
        return {"mixed": mixed.id, "movie": movie.id, "empty": empty.id}
    finally:
        session.close()


def _by_name(titles, name):
    return next(t for t in titles if t["name"] == name)


# ------------------------------------------------------- watch progress fraction


def test_watch_progress_fraction_helper():
    class Ep:
        def __init__(self, watched_at=None, progress_seconds=0, runtime_seconds=None):
            self.watched_at = watched_at
            self.progress_seconds = progress_seconds
            self.runtime_seconds = runtime_seconds

    assert watch_progress_fraction([]) == 0.0
    assert watch_progress_fraction(None) == 0.0
    eps = [
        Ep(watched_at=_watched()),
        Ep(progress_seconds=1800, runtime_seconds=3600),
        Ep(),
        Ep(progress_seconds=600, runtime_seconds=None),
    ]
    assert watch_progress_fraction(eps) == pytest.approx(0.375)
    # Over-progress clamps to 1.0 per episode.
    assert watch_progress_fraction(
        [Ep(progress_seconds=9999, runtime_seconds=100)]
    ) == pytest.approx(1.0)
    # Dict-shaped episodes work too (validator fallback over plain data).
    assert watch_progress_fraction(
        [{"watched_at": _watched(), "progress_seconds": 0, "runtime_seconds": 10}]
    ) == pytest.approx(1.0)


def test_watch_progress_fraction_list_detail_agree(client):
    ids = _seed_mixed(get_session_factory())

    titles = client.get("/api/titles").json()
    mixed = _by_name(titles, "Mixed Show")
    assert mixed["watch_progress_fraction"] == pytest.approx(0.375)
    movie = _by_name(titles, "Progress Movie")
    assert movie["watch_progress_fraction"] == pytest.approx(0.5)
    empty = _by_name(titles, "Empty Show")
    assert empty["watch_progress_fraction"] == 0.0

    detail = client.get(f"/api/titles/{ids['mixed']}").json()
    assert detail["watch_progress_fraction"] == pytest.approx(0.375)
    movie_detail = client.get(f"/api/titles/{ids['movie']}").json()
    assert movie_detail["watch_progress_fraction"] == pytest.approx(0.5)

    home = client.get("/api/home").json()
    recent = _by_name(home["recently_added"], "Mixed Show")
    assert recent["watch_progress_fraction"] == pytest.approx(0.375)


def test_watch_progress_fraction_validator_fallback(client):
    """ORM validate (unified-search path) derives the fraction."""
    ids = _seed_mixed(get_session_factory())
    session = get_session_factory()()
    try:
        title = session.get(Title, ids["mixed"])
        out = TitleOut.model_validate(title)
        assert out.watch_progress_fraction == pytest.approx(0.375)
        empty = TitleOut.model_validate(session.get(Title, ids["empty"]))
        assert empty.watch_progress_fraction == 0.0
    finally:
        session.close()


# ------------------------------------------------------- TMDB backdrop backfill


def _make_session(tmp_path):
    settings = Settings(
        db_path=tmp_path / "test.db",
        library_path=tmp_path / "library",
        tmdb_api_key=None,
    )
    init_db(settings)
    return get_session_factory(settings)()


def _client(handler):
    return httpx.AsyncClient(transport=httpx.MockTransport(handler))


def _route_handler(calls, *, find_status=200, image_status=200):
    def handler(request: httpx.Request) -> httpx.Response:
        url = str(request.url)
        calls.append(url)
        if "api.tvmaze.com" in url:
            return httpx.Response(
                200,
                json={
                    "id": 1871,
                    "name": "Mr. Robot",
                    "externals": {"imdb": "tt4158110"},
                },
            )
        if "/find/" in url:
            if find_status != 200:
                return httpx.Response(find_status, json={})
            return httpx.Response(
                200,
                json={
                    "tv_results": [{"id": 76331, "backdrop_path": "/mr-backdrop.jpg"}],
                    "movie_results": [],
                },
            )
        if "api.themoviedb.org" in url:
            return httpx.Response(
                200, json={"id": 76331, "backdrop_path": "/detail-backdrop.jpg"}
            )
        if "image.tmdb.org" in url:
            return httpx.Response(image_status, content=b"fake-image")
        return httpx.Response(404, content=b"nope")

    return handler


def test_tmdb_backdrop_backfill_via_imdb_find(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015)
        session.add(title)
        session.commit()
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            overview="Elliot.",
            imdb_id="tt4158110",
        )
        calls: list[str] = []

        async def run():
            async with _client(_route_handler(calls)) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                    api_key="test-key",
                )

        asyncio.run(run())
        assert title.backdrop_relpath == "data/posters/tmdb-76331-backdrop.jpg"
        assert (
            tmp_path / "data/posters/tmdb-76331-backdrop.jpg"
        ).read_bytes() == b"fake-image"
        assert any("/find/tt4158110" in c for c in calls)
        assert title.tmdb_id == 76331
    finally:
        session.close()
        reset_engine()


def test_tmdb_backdrop_backfill_via_tvmaze_show_imdb(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015)
        session.add(title)
        session.commit()
        # No imdb on the candidate: fetched from the TVmaze show externals.
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            overview="Elliot.",
        )
        calls: list[str] = []

        async def run():
            async with _client(_route_handler(calls)) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                    api_key="test-key",
                )

        asyncio.run(run())
        assert title.backdrop_relpath == "data/posters/tmdb-76331-backdrop.jpg"
        assert any("api.tvmaze.com/shows/1871" in c for c in calls)
    finally:
        session.close()
        reset_engine()


def test_tmdb_backdrop_backfill_skips_find_when_tmdb_id_set(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015, tmdb_id=555)
        session.add(title)
        session.commit()
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            overview="Elliot.",
            imdb_id="tt9999999",
        )
        calls: list[str] = []

        async def run():
            async with _client(_route_handler(calls)) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                    api_key="test-key",
                )

        asyncio.run(run())
        # Detail fetch for 555 (not 76331) — handler returns detail backdrop.
        assert title.backdrop_relpath == "data/posters/tmdb-555-backdrop.jpg"
        assert any("/tv/555" in c for c in calls)
        assert not any("/find/" in c for c in calls)
    finally:
        session.close()
        reset_engine()


def test_tmdb_backdrop_backfill_no_key_zero_calls(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015)
        session.add(title)
        session.commit()
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            overview="Elliot.",
            imdb_id="tt4158110",
        )
        calls: list[str] = []

        async def run():
            async with _client(_route_handler(calls)) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                    api_key="",
                )

        result = asyncio.run(run())
        assert result is title
        assert title.backdrop_relpath is None
        assert calls == []
    finally:
        session.close()
        reset_engine()


def test_tmdb_backdrop_fetch_failure_swallowed(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015)
        session.add(title)
        session.commit()
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            overview="Elliot.",
            imdb_id="tt4158110",
        )
        calls: list[str] = []

        async def run():
            async with _client(_route_handler(calls, image_status=500)) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                    api_key="test-key",
                )

        result = asyncio.run(run())  # must not raise
        assert result is title
        assert title.tvmaze_id == 1871
        assert title.backdrop_relpath is None
    finally:
        session.close()
        reset_engine()


def test_tmdb_backdrop_movie_path_unchanged(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = Title(kind=TitleKind.MOVIE, name="Some Movie", year=2021)
        session.add(title)
        session.commit()
        candidate = MetadataCandidate(
            external_source="tmdb",
            external_id=42,
            name="Some Movie",
            year=2021,
            overview="A movie.",
        )
        calls: list[str] = []

        async def run():
            async with _client(_route_handler(calls)) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                    api_key="test-key",
                )

        asyncio.run(run())
        assert title.tmdb_id == 42
        assert title.backdrop_relpath is None
        assert calls == []
    finally:
        session.close()
        reset_engine()


def test_find_tmdb_id_by_external_cached(tmp_path):
    calls: list[str] = []

    async def run():
        async with _client(_route_handler(calls)) as client:
            first = await find_tmdb_id_by_external(
                "tv", "tt7654321", client=client, api_key="test-key"
            )
            second = await find_tmdb_id_by_external(
                "tv", "tt7654321", client=client, api_key="test-key"
            )
            return first, second

    first, second = asyncio.run(run())
    assert first == second == 76331
    assert sum(1 for c in calls if "/find/" in c) == 1


# ------------------------------------------------------- import movie suggestions


@pytest.fixture()
def home(tmp_path, monkeypatch):
    monkeypatch.setattr(imports_api, "_home", lambda: tmp_path)
    return tmp_path


def _seed_movie(session_factory, name="Minority Report", year=2002):
    session = session_factory()
    try:
        title = Title(kind=TitleKind.MOVIE, name=name, year=year)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=1,
            name=name,
            filename="minority-report.mkv",
            size_bytes=1000,
            status=EpisodeStatus.AVAILABLE,
        )
        session.add(episode)
        session.commit()
        return title.id, episode.id
    finally:
        session.close()


def _write(path: Path, content=b"x" * 1234):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(content)
    return path


def test_import_scan_suggests_library_movie(client, home):
    _title_id, episode_id = _seed_movie(get_session_factory())
    downloads = home / "Downloads" / "Videos"
    _write(downloads / "Minority Report (2002) 1080p BluRay [Dual Audio].mkv")
    _write(downloads / "Completely.Different.Thing.1999.mkv")

    r = client.post("/api/import/scan", json={})
    assert r.status_code == 200, r.text
    items = {Path(i["path"]).name: i for i in r.json()["items"]}

    movie_item = items["Minority Report (2002) 1080p BluRay [Dual Audio].mkv"]
    assert movie_item["parsed_episode"] is None
    assert len(movie_item["suggestions"]) == 1
    suggestion = movie_item["suggestions"][0]
    assert suggestion["episode_id"] == episode_id
    assert suggestion["title_name"] == "Minority Report"
    assert suggestion["score"] >= 50

    unrelated = items["Completely.Different.Thing.1999.mkv"]
    assert unrelated["parsed_episode"] is None
    assert unrelated["suggestions"] == []
