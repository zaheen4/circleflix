"""Task 1 (Majors UX): richer metadata capture.

Episode runtime/stills + title genres/rating: TVmaze/TMDB parsing,
apply_metadata, library enrichment downloads, schemas, and the additive
init_db migration on a legacy DB. All offline (MockTransport / tmp dirs).
"""

import asyncio
import sqlite3

import httpx
import pytest

from app.config import Settings
from app.db import get_engine, get_session_factory, init_db, reset_engine
from app.metadata.matcher import (
    EpisodeMeta,
    MetadataCandidate,
    apply_metadata,
)
from app.metadata.tmdb import tmdb_search
from app.metadata.tvmaze import tvmaze_episodes, tvmaze_search
from app.models import Episode, Title, TitleKind
from app.schemas import EpisodeOut, MetadataCandidateOut, TitleOut


TVMAZE_SEARCH_PAYLOAD = [
    {
        "score": 12.345,
        "show": {
            "id": 1871,
            "name": "Mr. Robot",
            "premiered": "2015-06-24",
            "genres": ["Drama", "Science-Fiction"],
            "rating": {"average": 8.6},
            "image": {
                "medium": "https://static.tvmaze.com/uploads/images/medium_portrait/0/2370.jpg",
                "original": "https://static.tvmaze.com/uploads/images/original_untouched/0/2370.jpg",
            },
            "summary": "<p>A contemporary and culturally trending technological thriller.</p>",
        },
    },
    {
        "score": 1.0,
        "show": {
            "id": 9999,
            "name": "Robot Wars",
            "premiered": "2016-08-26",
            "rating": {"average": None},
            "image": None,
            "summary": "<p>Robot combat.</p>",
        },
    },
]

TVMAZE_EPISODES_PAYLOAD = [
    {
        "id": 1001,
        "season": 1,
        "number": 1,
        "name": "eps1.0_hellofriend.mov",
        "airdate": "2015-06-24",
        "runtime": 45,
        "image": {
            "medium": "https://static.tvmaze.com/uploads/images/medium_episode/1/1001.jpg",
            "original": "https://static.tvmaze.com/uploads/images/original_episode/1/1001.jpg",
        },
    },
    {
        "id": 1002,
        "season": 1,
        "number": 2,
        "name": "eps1.1_ones-and-zeroes.mpeg",
        "airdate": "2015-07-01",
        "runtime": None,
        "averageRuntime": 30,
        "image": None,
    },
    {
        "id": 1003,
        "season": 1,
        "number": 3,
        "name": "eps1.2",
        "airdate": "2015-07-08",
        "runtime": None,
        "image": {"original": "https://static.tvmaze.com/img/orig-only.jpg"},
    },
]

TMDB_TV_PAYLOAD = {
    "results": [
        {
            "id": 76331,
            "name": "Mr. Robot",
            "first_air_date": "2015-06-24",
            "poster_path": "/mrrobot-poster.jpg",
            "backdrop_path": None,
            "overview": "Elliot story.",
            "vote_average": 8.4,
            "genre_ids": [18, 80],
        }
    ]
}


def _client(handler):
    return httpx.AsyncClient(transport=httpx.MockTransport(handler))


def _make_session(tmp_path):
    settings = Settings(
        db_path=tmp_path / "test.db",
        library_path=tmp_path / "library",
    )
    init_db(settings)
    return get_session_factory(settings)()


# --------------------------------------------------------------------- TVmaze


def test_tvmaze_search_parses_genres_and_rating():
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, json=TVMAZE_SEARCH_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tvmaze_search("mr robot", client=client)

    candidates = asyncio.run(run())
    assert candidates[0].genres == ["Drama", "Science-Fiction"]
    assert candidates[0].rating == 8.6
    # Missing genres / null average rating -> [] / None (never a crash).
    assert candidates[1].genres == []
    assert candidates[1].rating is None


def test_tvmaze_episodes_parse_runtime_and_image():
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, json=TVMAZE_EPISODES_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tvmaze_episodes(1871, client=client)

    episodes = asyncio.run(run())
    first, second, third = episodes
    # runtime minutes -> seconds; medium image preferred over original.
    assert first.runtime_seconds == 45 * 60
    assert first.image_url == TVMAZE_EPISODES_PAYLOAD[0]["image"]["medium"]
    assert first.external_id == 1001
    # runtime null -> averageRuntime (show-level fallback) minutes -> seconds.
    assert second.runtime_seconds == 30 * 60
    assert second.image_url is None
    assert second.external_id == 1002
    # No runtime/averageRuntime -> None; original-only image still used.
    assert third.runtime_seconds is None
    assert third.image_url == "https://static.tvmaze.com/img/orig-only.jpg"


# ----------------------------------------------------------------------- TMDB


def test_tmdb_search_parses_rating_and_leaves_genres_empty():
    """TMDB search payloads carry genre_ids only (no names without a
    separate genre-list fetch, which tmdb.py does not do) -> [] here,
    while vote_average maps to rating."""

    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, json=TMDB_TV_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tmdb_search(
                "Mr Robot", "tv", client=client, api_key="k"
            )

    candidates = asyncio.run(run())
    assert candidates[0].rating == 8.4
    assert candidates[0].genres == []


# --------------------------------------------------------------- apply_metadata


def test_apply_metadata_sets_genres_and_rating(tmp_path):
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
            overview="Elliot story.",
            genres=["Drama", "Science-Fiction"],
            rating=8.6,
        )

        async def run():
            async with _client(lambda r: httpx.Response(500)) as client:
                return await apply_metadata(session, title, candidate, client=client)

        asyncio.run(run())
        assert title.genres == ["Drama", "Science-Fiction"]
        assert title.rating == 8.6

        session.expire_all()
        reloaded = session.query(Title).filter_by(id=title.id).one()
        assert reloaded.genres == ["Drama", "Science-Fiction"]
        assert reloaded.rating == 8.6
        out = TitleOut.model_validate(reloaded)
        assert out.genres == ["Drama", "Science-Fiction"]
        assert out.rating == 8.6
    finally:
        session.close()
        reset_engine()


def test_title_out_genres_never_null():
    title = Title(id=1, kind=TitleKind.TV, name="X")
    title.genres = None  # pre-flush / legacy-shaped attribute
    title.rating = None
    # created_at comes from the server default on a real row; supply one
    # here so the schema object is fully constructible offline.
    from datetime import datetime, timezone

    title.created_at = datetime.now(timezone.utc)
    out = TitleOut.model_validate(title)
    assert out.genres == []
    assert out.rating is None


def test_candidate_schema_roundtrips_genres_and_rating():
    payload = MetadataCandidateOut(
        external_source="tvmaze",
        external_id=1871,
        name="Mr. Robot",
        genres=["Drama"],
        rating=8.6,
    )
    assert payload.genres == ["Drama"]
    assert payload.rating == 8.6
    # Defaults for old payloads that carry neither field.
    legacy = MetadataCandidateOut(
        external_source="tmdb", external_id=1, name="Old"
    )
    assert legacy.genres == []
    assert legacy.rating is None


# ------------------------------------------------------------------ enrichment


def _seed_title_with_episodes(session):
    title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015, tvmaze_id=1871)
    session.add(title)
    session.flush()
    session.add_all(
        [
            Episode(title_id=title.id, season_number=1, number=1, name="file1"),
            Episode(title_id=title.id, season_number=1, number=2, name="file2"),
            Episode(title_id=title.id, season_number=1, number=3, name="file3"),
        ]
    )
    session.commit()
    return title


def test_enrichment_stores_runtime_and_downloads_thumb(tmp_path, monkeypatch):
    from app.api import library as library_api

    session = _make_session(tmp_path)
    try:
        title = _seed_title_with_episodes(session)
        metas = [
            EpisodeMeta(
                season=1,
                number=1,
                name="eps1.0_hellofriend.mov",
                airdate="2015-06-24",
                runtime_seconds=2700,
                image_url="https://static.tvmaze.com/img/still.jpg",
                external_id=501,
            ),
            EpisodeMeta(
                season=1,
                number=2,
                name="eps1.1",
                airdate="2015-07-01",
                runtime_seconds=1800,
                image_url=None,
                external_id=502,
            ),
            EpisodeMeta(
                season=1,
                number=3,
                name="eps1.2",
                airdate="2015-07-08",
                runtime_seconds=None,
                image_url=None,
                external_id=None,
            ),
        ]

        async def fake_episodes(show_id, client=None, **kwargs):
            return metas

        monkeypatch.setattr(library_api, "tvmaze_episodes", fake_episodes)
        image_bytes = b"\xff\xd8\xff\xe0fake-still"

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(
                200, content=image_bytes, headers={"content-type": "image/jpeg"}
            )

        async def run():
            async with _client(handler) as client:
                await library_api._enrich_episodes_with_tvmaze(
                    session,
                    title,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        asyncio.run(run())

        session.expire_all()
        eps = {
            e.number: e
            for e in session.query(Episode).filter_by(title_id=title.id).all()
        }
        assert eps[1].runtime_seconds == 2700
        assert eps[1].thumb_relpath == "data/posters/ep-501.jpg"
        assert (
            tmp_path / "data" / "posters" / "ep-501.jpg"
        ).read_bytes() == image_bytes
        assert EpisodeOut.model_validate(eps[1]).thumb_relpath == (
            "data/posters/ep-501.jpg"
        )
        assert EpisodeOut.model_validate(eps[1]).runtime_seconds == 2700
        # No image -> thumb stays None, runtime still stored.
        assert eps[2].runtime_seconds == 1800
        assert eps[2].thumb_relpath is None
        # No runtime/image -> both stay None, name still enriched.
        assert eps[3].runtime_seconds is None
        assert eps[3].thumb_relpath is None
        assert eps[3].name == "eps1.2"
    finally:
        session.close()
        reset_engine()


def test_enrichment_thumb_failure_is_swallowed(tmp_path, monkeypatch):
    from app.api import library as library_api

    session = _make_session(tmp_path)
    try:
        title = _seed_title_with_episodes(session)
        metas = [
            EpisodeMeta(
                season=1,
                number=1,
                name="eps1.0",
                airdate="2015-06-24",
                runtime_seconds=2700,
                image_url="https://static.tvmaze.com/img/still.jpg",
                external_id=501,
            )
        ]

        async def fake_episodes(show_id, client=None, **kwargs):
            return metas

        monkeypatch.setattr(library_api, "tvmaze_episodes", fake_episodes)

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(
                200, content=b"not-an-image", headers={"content-type": "text/html"}
            )

        async def run():
            async with _client(handler) as client:
                await library_api._enrich_episodes_with_tvmaze(
                    session,
                    title,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        asyncio.run(run())  # must not raise
        ep = (
            session.query(Episode)
            .filter_by(title_id=title.id, season_number=1, number=1)
            .one()
        )
        assert ep.runtime_seconds == 2700
        assert ep.thumb_relpath is None
    finally:
        session.close()
        reset_engine()


# ------------------------------------------------------------------ migration


def test_migration_adds_columns_to_legacy_db_idempotently(tmp_path):
    db_path = tmp_path / "legacy.db"
    conn = sqlite3.connect(db_path)
    try:
        conn.executescript(
            """
            CREATE TABLE titles (
                id INTEGER PRIMARY KEY,
                kind VARCHAR NOT NULL,
                name VARCHAR NOT NULL,
                year INTEGER,
                synopsis TEXT,
                poster_relpath VARCHAR,
                backdrop_relpath VARCHAR,
                tvmaze_id INTEGER,
                tmdb_id INTEGER,
                source_url VARCHAR,
                created_at DATETIME NOT NULL
            );
            CREATE TABLE episodes (
                id INTEGER PRIMARY KEY,
                title_id INTEGER NOT NULL REFERENCES titles(id),
                season_number INTEGER,
                number INTEGER,
                name VARCHAR,
                airdate VARCHAR,
                filename VARCHAR,
                file_url VARCHAR,
                size_bytes BIGINT,
                quality VARCHAR,
                host VARCHAR,
                status VARCHAR NOT NULL,
                watched_at DATETIME,
                progress_seconds INTEGER NOT NULL
            );
            INSERT INTO titles (id, kind, name, created_at)
            VALUES (1, 'tv', 'Mr. Robot', '2015-06-24 00:00:00');
            INSERT INTO episodes (id, title_id, season_number, number, name,
                                  status, progress_seconds)
            VALUES (1, 1, 1, 1, 'eps1.0', 'available', 0);
            """
        )
        conn.commit()
    finally:
        conn.close()

    settings = Settings(db_path=db_path, library_path=tmp_path / "library")
    try:
        init_db(settings)
        engine = get_engine(settings)
        from sqlalchemy import inspect

        inspector = inspect(engine)
        title_cols = {c["name"] for c in inspector.get_columns("titles")}
        episode_cols = {c["name"] for c in inspector.get_columns("episodes")}
        assert {"genres", "rating"} <= title_cols
        assert {"runtime_seconds", "thumb_relpath"} <= episode_cols

        session = get_session_factory(settings)()
        try:
            title = session.get(Title, 1)
            assert title.genres == []
            assert title.rating is None
            ep = session.get(Episode, 1)
            assert ep.runtime_seconds is None
            assert ep.thumb_relpath is None
        finally:
            session.close()

        # Idempotent: a second init_db neither errors nor duplicates.
        init_db(settings)
        title_cols2 = {
            c["name"] for c in inspect(engine).get_columns("titles")
        }
        assert title_cols2 == title_cols
    finally:
        reset_engine()


# ------------------------------------------- bounded-concurrency still downloads
# Fix round: enrichment must not download stills strictly sequentially (one
# fresh AsyncClient, one episode at a time) inside the add/match request.
# Bounded to 4 concurrent downloads over ONE shared client; semantics
# (runtime fill, skip-known-thumb, per-item failure swallow, single commit)
# unchanged, and still synchronous within the request (no fire-and-forget).


class _RecordingThumbTransport(httpx.AsyncBaseTransport):
    """Async transport recording peak in-flight requests."""

    def __init__(self, fail_urls=()):
        self.in_flight = 0
        self.max_in_flight = 0
        self.urls: list[str] = []
        self.fail_urls = set(fail_urls)

    async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
        url = str(request.url)
        self.urls.append(url)
        self.in_flight += 1
        self.max_in_flight = max(self.max_in_flight, self.in_flight)
        try:
            await asyncio.sleep(0.05)
            if url in self.fail_urls:
                return httpx.Response(
                    500, content=b"boom", request=request
                )
            return httpx.Response(
                200,
                content=b"fake-still:" + url.encode(),
                headers={"content-type": "image/jpeg"},
                request=request,
            )
        finally:
            self.in_flight -= 1


def _seed_many_episodes(session, count, *, preset_thumb_number=None):
    title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015, tvmaze_id=1871)
    session.add(title)
    session.flush()
    for number in range(1, count + 1):
        thumb = (
            f"data/posters/ep-{900 + number}.jpg"
            if number == preset_thumb_number
            else None
        )
        session.add(
            Episode(
                title_id=title.id,
                season_number=1,
                number=number,
                name=f"file{number}",
                thumb_relpath=thumb,
            )
        )
    session.commit()
    return title


def _many_metas(count, *, base_id=600):
    return [
        EpisodeMeta(
            season=1,
            number=number,
            name=f"eps{number}",
            airdate="2015-06-24",
            runtime_seconds=number * 60,
            image_url=f"https://static.tvmaze.com/img/still-{number}.jpg",
            external_id=base_id + number,
        )
        for number in range(1, count + 1)
    ]


def test_enrichment_thumb_downloads_bounded_concurrency(tmp_path, monkeypatch):
    from app.api import library as library_api

    session = _make_session(tmp_path)
    try:
        # 12 episodes need thumbs; #13 already points at its ep-<id>.jpg
        # and must be skipped (no request for its still).
        title = _seed_many_episodes(session, 13, preset_thumb_number=13)
        metas = _many_metas(13, base_id=600)
        metas[12] = EpisodeMeta(
            season=1,
            number=13,
            name="eps13",
            airdate="2015-06-24",
            runtime_seconds=13 * 60,
            image_url="https://static.tvmaze.com/img/still-13.jpg",
            external_id=913,
        )

        async def fake_episodes(show_id, client=None, **kwargs):
            return metas

        monkeypatch.setattr(library_api, "tvmaze_episodes", fake_episodes)
        transport = _RecordingThumbTransport()

        async def run():
            async with httpx.AsyncClient(transport=transport) as client:
                await library_api._enrich_episodes_with_tvmaze(
                    session,
                    title,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        asyncio.run(run())

        assert transport.max_in_flight <= 4, transport.max_in_flight
        assert transport.max_in_flight >= 2, transport.max_in_flight  # parallel
        assert len(transport.urls) == 12
        assert "https://static.tvmaze.com/img/still-13.jpg" not in transport.urls

        session.expire_all()
        eps = {
            e.number: e
            for e in session.query(Episode).filter_by(title_id=title.id).all()
        }
        for number in range(1, 13):
            assert eps[number].runtime_seconds == number * 60
            expected = f"data/posters/ep-{600 + number}.jpg"
            assert eps[number].thumb_relpath == expected
            assert (tmp_path / expected).is_file()
        # Pre-known thumb untouched (still runtime-enriched).
        assert eps[13].thumb_relpath == "data/posters/ep-913.jpg"
        assert eps[13].runtime_seconds == 13 * 60
    finally:
        session.close()
        reset_engine()


def test_enrichment_thumb_downloads_share_one_client(tmp_path, monkeypatch):
    from app.api import library as library_api

    session = _make_session(tmp_path)
    try:
        title = _seed_many_episodes(session, 8)
        metas = _many_metas(8, base_id=800)

        async def fake_episodes(show_id, client=None, **kwargs):
            return metas

        monkeypatch.setattr(library_api, "tvmaze_episodes", fake_episodes)
        transport = _RecordingThumbTransport()
        real_async_client = httpx.AsyncClient
        created: list[int] = []

        def factory(*args, **kwargs):
            created.append(1)
            kwargs.setdefault("transport", transport)
            return real_async_client(*args, **kwargs)

        monkeypatch.setattr(httpx, "AsyncClient", factory)
        # No injected client: enrichment must create exactly ONE client for
        # the whole batch (not one fresh client per download).
        asyncio.run(
            library_api._enrich_episodes_with_tvmaze(
                session,
                title,
                posters_dir=tmp_path / "data" / "posters",
                project_root=tmp_path,
            )
        )

        assert len(created) == 1, created
        assert transport.max_in_flight <= 4, transport.max_in_flight
        assert transport.max_in_flight >= 2, transport.max_in_flight
        assert len(transport.urls) == 8

        session.expire_all()
        eps = {
            e.number: e
            for e in session.query(Episode).filter_by(title_id=title.id).all()
        }
        for number in range(1, 9):
            assert eps[number].thumb_relpath == f"data/posters/ep-{800 + number}.jpg"
    finally:
        session.close()
        reset_engine()


def test_enrichment_thumb_failure_injection_keeps_runtime_and_other_thumbs(
    tmp_path, monkeypatch
):
    from app.api import library as library_api

    session = _make_session(tmp_path)
    try:
        title = _seed_many_episodes(session, 8)
        metas = _many_metas(8, base_id=700)
        fail_url = "https://static.tvmaze.com/img/still-3.jpg"

        async def fake_episodes(show_id, client=None, **kwargs):
            return metas

        monkeypatch.setattr(library_api, "tvmaze_episodes", fake_episodes)
        transport = _RecordingThumbTransport(fail_urls={fail_url})

        async def run():
            async with httpx.AsyncClient(transport=transport) as client:
                await library_api._enrich_episodes_with_tvmaze(
                    session,
                    title,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        asyncio.run(run())  # one failed still must not fail enrichment

        assert transport.max_in_flight <= 4, transport.max_in_flight
        session.expire_all()
        eps = {
            e.number: e
            for e in session.query(Episode).filter_by(title_id=title.id).all()
        }
        # Failed item: runtime filled regardless, thumb stays None, no file.
        assert eps[3].runtime_seconds == 180
        assert eps[3].thumb_relpath is None
        assert not (tmp_path / "data" / "posters" / "ep-703.jpg").exists()
        for number in (1, 2, 4, 5, 6, 7, 8):
            assert eps[number].runtime_seconds == number * 60
            assert eps[number].thumb_relpath == f"data/posters/ep-{700 + number}.jpg"
    finally:
        session.close()
        reset_engine()
