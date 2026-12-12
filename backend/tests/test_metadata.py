import asyncio

import httpx
import pytest

from app.config import Settings
from app.db import get_session_factory, init_db, reset_engine
from app.metadata.matcher import (
    EpisodeMeta,
    MetadataCandidate,
    MetadataUnavailable,
    apply_metadata,
    find_candidates,
)
from app.metadata.matcher import MetadataUnavailable as MatcherUnavailable
from app.metadata import tmdb as tmdb_module
from app.metadata.tmdb import tmdb_image_url, tmdb_search
from app.metadata.tvmaze import (
    MetadataUnavailable as TVMazeUnavailable,
)
from app.metadata.tvmaze import tvmaze_episodes, tvmaze_search
from app.models import Title, TitleKind

# Real-shaped fixtures (trimmed): TVmaze search for "mr robot" and
# GET /shows/1871/episodes, captured in planning (verified live).
TVMAZE_SEARCH_PAYLOAD = [
    {
        "score": 12.345,
        "show": {
            "id": 1871,
            "name": "Mr. Robot",
            "premiered": "2015-06-24",
            "image": {
                "medium": "https://static.tvmaze.com/uploads/images/medium_portrait/0/2370.jpg",
                "original": "https://static.tvmaze.com/uploads/images/original_untouched/0/2370.jpg",
            },
            "summary": "<p>A contemporary and culturally trending technological thriller.</p>",
            "externals": {"imdb": "tt4158110"},
        },
    },
    {
        "score": 3.1,
        "show": {
            "id": 9999,
            "name": "Robot Wars",
            "premiered": "2016-08-26",
            "image": None,
            "summary": "<p>Robot combat.</p>",
            "externals": {"imdb": "tt5000000"},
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
    },
    {
        "id": 1002,
        "season": 1,
        "number": 2,
        "name": "eps1.1_ones-and-zeroes.mpeg",
        "airdate": "2015-07-01",
    },
    {
        "id": 1003,
        "season": 0,
        "number": 1,
        "name": "special",
        "airdate": "",
    },
]

TMDB_TV_PAYLOAD = {
    "page": 1,
    "results": [
        {
            "id": 76331,
            "name": "Mr. Robot",
            "first_air_date": "2015-06-24",
            "poster_path": "/mrrobot-poster.jpg",
            "backdrop_path": "/mrrobot-backdrop.jpg",
            "overview": "Elliot, a cyber-security engineer by day.",
        },
        {
            "id": 555,
            "name": "Distinct Show",
            "first_air_date": "2020-01-05",
            "poster_path": "/distinct.jpg",
            "backdrop_path": None,
            "overview": "A distinct show.",
        },
    ],
}

TMDB_MOVIE_PAYLOAD = {
    "results": [
        {
            "id": 42,
            "title": "Some Movie",
            "release_date": "2021-11-02",
            "poster_path": "/movie.jpg",
            "backdrop_path": "/movie-backdrop.jpg",
            "overview": "A movie.",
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
    session = get_session_factory(settings)()
    return session


def _make_title(session, kind=TitleKind.TV, name="Mr. Robot", year=2015):
    title = Title(kind=kind, name=name, year=year)
    session.add(title)
    session.commit()
    return title


# ---------------------------------------------------------------- TVmaze


def test_metadata_unavailable_same_class_in_both_modules():
    assert TVMazeUnavailable is MatcherUnavailable is MetadataUnavailable


def test_tvmaze_search_parses_candidates():
    seen = {}

    def handler(request: httpx.Request) -> httpx.Response:
        seen["url"] = str(request.url)
        seen["params"] = dict(request.url.params)
        return httpx.Response(200, json=TVMAZE_SEARCH_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tvmaze_search("mr robot", client=client)

    candidates = asyncio.run(run())
    assert seen["params"] == {"q": "mr robot"}
    assert seen["url"].startswith("https://api.tvmaze.com/search/shows")
    assert len(candidates) == 2
    first = candidates[0]
    assert isinstance(first, MetadataCandidate)
    assert first.external_source == "tvmaze"
    assert first.external_id == 1871
    assert first.name == "Mr. Robot"
    assert first.year == 2015
    assert first.poster_url == TVMAZE_SEARCH_PAYLOAD[0]["show"]["image"]["medium"]
    assert first.overview == "A contemporary and culturally trending technological thriller."
    assert first.backdrop_url is None
    # Second result has no image / premiered year still parsed.
    assert candidates[1].poster_url is None
    assert candidates[1].year == 2016


def test_tvmaze_episodes_parses_episode_meta():
    seen = {}

    def handler(request: httpx.Request) -> httpx.Response:
        seen["path"] = request.url.path
        return httpx.Response(200, json=TVMAZE_EPISODES_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tvmaze_episodes(1871, client=client)

    episodes = asyncio.run(run())
    assert seen["path"] == "/shows/1871/episodes"
    assert len(episodes) == 3
    first = episodes[0]
    assert isinstance(first, EpisodeMeta)
    assert first.season == 1
    assert first.number == 1
    assert first.name == "eps1.0_hellofriend.mov"
    assert first.airdate == "2015-06-24"
    # Empty airdate normalizes to None.
    assert episodes[2].airdate is None


def test_tvmaze_429_then_success_retries_once():
    calls = {"count": 0}

    def handler(request: httpx.Request) -> httpx.Response:
        calls["count"] += 1
        if calls["count"] == 1:
            return httpx.Response(429, json={"message": "Rate Limited"})
        return httpx.Response(200, json=TVMAZE_EPISODES_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tvmaze_episodes(1871, client=client, retry_delay=0)

    episodes = asyncio.run(run())
    assert calls["count"] == 2
    assert episodes[0].name == "eps1.0_hellofriend.mov"


def test_tvmaze_search_429_then_success_retries_once():
    calls = {"count": 0}

    def handler(request: httpx.Request) -> httpx.Response:
        calls["count"] += 1
        if calls["count"] == 1:
            return httpx.Response(429, headers={"Retry-After": "0"})
        return httpx.Response(200, json=TVMAZE_SEARCH_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tvmaze_search("mr robot", client=client, retry_delay=0)

    candidates = asyncio.run(run())
    assert calls["count"] == 2
    assert candidates[0].external_id == 1871


def test_tvmaze_429_twice_raises_metadata_unavailable():
    calls = {"count": 0}

    def handler(request: httpx.Request) -> httpx.Response:
        calls["count"] += 1
        return httpx.Response(429, json={"message": "Rate Limited"})

    async def run_search():
        async with _client(handler) as client:
            return await tvmaze_search("mr robot", client=client, retry_delay=0)

    async def run_episodes():
        async with _client(handler) as client:
            return await tvmaze_episodes(1871, client=client, retry_delay=0)

    with pytest.raises(MetadataUnavailable):
        asyncio.run(run_search())
    assert calls["count"] == 2

    calls["count"] = 0
    with pytest.raises(MetadataUnavailable):
        asyncio.run(run_episodes())
    assert calls["count"] == 2


# ------------------------------------------------------------------- TMDB


def test_tmdb_no_key_returns_empty_and_never_raises():
    def handler(request: httpx.Request) -> httpx.Response:
        raise AssertionError("TMDB must not be called without an API key")

    async def run():
        async with _client(handler) as client:
            return await tmdb_search(
                "Mr Robot", "tv", client=client, settings=Settings(tmdb_api_key=None)
            )

    assert asyncio.run(run()) == []

    async def run_with_empty_key():
        async with _client(handler) as client:
            return await tmdb_search(
                "Mr Robot", "movie", client=client, settings=Settings(tmdb_api_key="")
            )

    assert asyncio.run(run_with_empty_key()) == []


def test_tmdb_search_with_key_parses_and_uses_bearer_auth():
    seen = {}

    def handler(request: httpx.Request) -> httpx.Response:
        seen["path"] = request.url.path
        seen["auth"] = request.headers.get("Authorization")
        seen["params"] = dict(request.url.params)
        return httpx.Response(200, json=TMDB_TV_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tmdb_search(
                "Mr Robot",
                "tv",
                client=client,
                settings=Settings(tmdb_api_key="secret-key"),
            )

    candidates = asyncio.run(run())
    assert seen["path"] == "/3/search/tv"
    assert seen["auth"] == "Bearer secret-key"
    assert seen["params"]["query"] == "Mr Robot"
    assert len(candidates) == 2
    first = candidates[0]
    assert first.external_source == "tmdb"
    assert first.external_id == 76331
    assert first.name == "Mr. Robot"
    assert first.year == 2015
    assert first.poster_url == "https://image.tmdb.org/t/p/w500/mrrobot-poster.jpg"
    assert first.backdrop_url == "https://image.tmdb.org/t/p/w500/mrrobot-backdrop.jpg"
    assert first.overview == "Elliot, a cyber-security engineer by day."


def test_tmdb_search_movie_uses_title_and_release_date():
    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/3/search/movie"
        return httpx.Response(200, json=TMDB_MOVIE_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tmdb_search(
                "Some Movie", "movie", client=client, api_key="k"
            )

    candidates = asyncio.run(run())
    assert candidates[0].name == "Some Movie"
    assert candidates[0].year == 2021
    assert candidates[0].external_id == 42


TMDB_MOVIE_GENRE_PAYLOAD = {
    "results": [
        {
            "id": 180,
            "title": "Minority Report",
            "release_date": "2002-06-20",
            "genre_ids": [28, 878, 9999],
            "overview": "A cop accused of a future crime.",
            "vote_average": 7.362,
        }
    ]
}
TMDB_GENRE_LIST_PAYLOAD = {
    "genres": [
        {"id": 28, "name": "Action"},
        {"id": 878, "name": "Science Fiction"},
    ]
}


def test_tmdb_search_maps_genre_ids_via_genre_list():
    tmdb_module._genre_map_cache.clear()
    calls = {"genre": 0, "search": 0}

    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.path == "/3/genre/movie/list":
            calls["genre"] += 1
            return httpx.Response(200, json=TMDB_GENRE_LIST_PAYLOAD)
        calls["search"] += 1
        return httpx.Response(200, json=TMDB_MOVIE_GENRE_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tmdb_search(
                "Minority Report", "movie", client=client, api_key="k"
            )

    candidates = asyncio.run(run())
    assert calls == {"genre": 1, "search": 1}
    assert candidates[0].genres == ["Action", "Science Fiction"]


def test_tmdb_genre_map_cached_across_searches():
    tmdb_module._genre_map_cache.clear()
    calls = {"genre": 0}

    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.path == "/3/genre/movie/list":
            calls["genre"] += 1
            return httpx.Response(200, json=TMDB_GENRE_LIST_PAYLOAD)
        return httpx.Response(200, json=TMDB_MOVIE_GENRE_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            first = await tmdb_search(
                "Minority Report", "movie", client=client, api_key="k"
            )
            second = await tmdb_search(
                "Minority Report", "movie", client=client, api_key="k"
            )
            return first, second

    first, second = asyncio.run(run())
    assert calls["genre"] == 1
    assert second[0].genres == ["Action", "Science Fiction"]


def test_tmdb_genre_list_failure_degrades_to_empty_genres():
    tmdb_module._genre_map_cache.clear()

    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.path == "/3/genre/movie/list":
            return httpx.Response(500, json={"status_message": "boom"})
        return httpx.Response(200, json=TMDB_MOVIE_GENRE_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await tmdb_search(
                "Minority Report", "movie", client=client, api_key="k"
            )

    candidates = asyncio.run(run())
    assert len(candidates) == 1
    assert candidates[0].genres == []


def test_tmdb_image_url():
    assert tmdb_image_url("/abc.jpg") == "https://image.tmdb.org/t/p/w500/abc.jpg"
    assert (
        tmdb_image_url("/abc.jpg", size="w780")
        == "https://image.tmdb.org/t/p/w780/abc.jpg"
    )
    assert tmdb_image_url("abc.jpg") == "https://image.tmdb.org/t/p/w500/abc.jpg"
    assert tmdb_image_url(None) is None
    assert tmdb_image_url("") is None


# -------------------------------------------------------------- find_candidates


def test_find_candidates_tvmaze_first_merges_tmdb_deduped():
    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.host == "api.tvmaze.com":
            return httpx.Response(200, json=TVMAZE_SEARCH_PAYLOAD)
        if request.url.host == "api.themoviedb.org":
            return httpx.Response(200, json=TMDB_TV_PAYLOAD)
        return httpx.Response(404)

    async def run():
        async with _client(handler) as client:
            return await find_candidates(
                "Mr Robot",
                2015,
                client=client,
                settings=Settings(tmdb_api_key="secret-key"),
            )

    candidates = asyncio.run(run())
    # TVmaze results first (in TVmaze order), TMDB appended after dedupe:
    # the TMDB "Mr. Robot" (76331, 2015) duplicates TVmaze 1871 and is dropped.
    assert [(c.external_source, c.external_id) for c in candidates] == [
        ("tvmaze", 1871),
        ("tvmaze", 9999),
        ("tmdb", 555),
    ]
    assert candidates[0].name == "Mr. Robot"


def test_find_candidates_without_tmdb_key_returns_only_tvmaze():
    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.host == "api.themoviedb.org":
            raise AssertionError("TMDB must not be called without a key")
        return httpx.Response(200, json=TVMAZE_SEARCH_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await find_candidates(
                "Mr Robot", 2015, client=client, settings=Settings(tmdb_api_key=None)
            )

    candidates = asyncio.run(run())
    assert [c.external_source for c in candidates] == ["tvmaze", "tvmaze"]


def test_find_candidates_movie_skips_tvmaze():
    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.host == "api.tvmaze.com":
            raise AssertionError("TVmaze must not be searched for movies")
        assert request.url.path == "/3/search/movie"
        return httpx.Response(200, json=TMDB_MOVIE_PAYLOAD)

    async def run():
        async with _client(handler) as client:
            return await find_candidates(
                "Some Movie",
                2021,
                kind="movie",
                client=client,
                settings=Settings(tmdb_api_key="k"),
            )

    candidates = asyncio.run(run())
    assert [(c.external_source, c.external_id) for c in candidates] == [("tmdb", 42)]


# -------------------------------------------------------------- apply_metadata


def test_apply_metadata_sets_ids_synopsis_and_downloads_poster(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = _make_title(session)
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            poster_url="https://static.tvmaze.com/img/poster.jpg",
            overview="Elliot story.",
        )
        image_bytes = b"\xff\xd8\xff\xe0fake-jpeg"

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(200, content=image_bytes)

        async def run():
            async with _client(handler) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        result = asyncio.run(run())
        assert result is title
        assert title.tvmaze_id == 1871
        assert title.tmdb_id is None
        assert title.synopsis == "Elliot story."
        assert title.poster_relpath == "data/posters/tvmaze-1871.jpg"
        poster_file = tmp_path / "data" / "posters" / "tvmaze-1871.jpg"
        assert poster_file.read_bytes() == image_bytes

        # Persisted: a fresh query in the same session sees the update.
        session.expire_all()
        reloaded = session.query(Title).filter_by(id=title.id).one()
        assert reloaded.tvmaze_id == 1871
        assert reloaded.poster_relpath == "data/posters/tvmaze-1871.jpg"
    finally:
        session.close()
        reset_engine()


def test_apply_metadata_tmdb_candidate_sets_tmdb_id_and_backdrop(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = _make_title(session, kind=TitleKind.MOVIE, name="Some Movie", year=2021)
        candidate = MetadataCandidate(
            external_source="tmdb",
            external_id=42,
            name="Some Movie",
            year=2021,
            poster_url="https://image.tmdb.org/t/p/w500/movie.jpg",
            overview="A movie.",
            backdrop_url="https://image.tmdb.org/t/p/w500/movie-backdrop.jpg",
        )

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(200, content=b"img:" + request.url.path.encode())

        async def run():
            async with _client(handler) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        asyncio.run(run())
        assert title.tmdb_id == 42
        assert title.tvmaze_id is None
        assert title.synopsis == "A movie."
        assert title.poster_relpath == "data/posters/tmdb-42.jpg"
        assert title.backdrop_relpath == "data/posters/tmdb-42-backdrop.jpg"
        assert (tmp_path / "data" / "posters" / "tmdb-42.jpg").exists()
        assert (tmp_path / "data" / "posters" / "tmdb-42-backdrop.jpg").exists()
    finally:
        session.close()
        reset_engine()


def test_apply_metadata_poster_failure_does_not_fail_apply(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = _make_title(session)
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            poster_url="https://static.tvmaze.com/img/poster.jpg",
            overview="Elliot story.",
        )

        def handler(request: httpx.Request) -> httpx.Response:
            return httpx.Response(500, text="boom")

        async def run():
            async with _client(handler) as client:
                return await apply_metadata(
                    session,
                    title,
                    candidate,
                    client=client,
                    posters_dir=tmp_path / "data" / "posters",
                    project_root=tmp_path,
                )

        result = asyncio.run(run())
        assert result is title
        assert title.tvmaze_id == 1871
        assert title.synopsis == "Elliot story."
        assert title.poster_relpath is None
        assert title.backdrop_relpath is None
    finally:
        session.close()
        reset_engine()


def test_apply_metadata_network_failure_does_not_fail_apply(tmp_path):
    session = _make_session(tmp_path)
    try:
        title = _make_title(session)
        candidate = MetadataCandidate(
            external_source="tvmaze",
            external_id=1871,
            name="Mr. Robot",
            year=2015,
            poster_url="https://static.tvmaze.com/img/poster.jpg",
            overview="Elliot story.",
        )

        def handler(request: httpx.Request) -> httpx.Response:
            raise httpx.ConnectError("offline", request=request)

        async def run():
            async with _client(handler) as client:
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
        assert title.poster_relpath is None
    finally:
        session.close()
        reset_engine()
