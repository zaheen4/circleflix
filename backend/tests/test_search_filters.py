"""Unified search, title filter/sort, progress fraction.

All offline: ``search_posts`` is monkeypatched at its endpoint-module
binding (``app.api.sources.search_posts``, same pattern as the existing
``/api/sources/search`` tests in test_bridge.py); titles are seeded in a
tmp DB via the ``client`` fixture's session factory.
"""

from datetime import datetime, timedelta, timezone

import pytest

from app.api import sources as sources_api
from app.db import get_session_factory
from app.models import Episode, EpisodeStatus, Title, TitleKind
from app.scraper.posts import PostSummary


def _post(post_id, name):
    return PostSummary(
        post_id=post_id,
        name=name,
        year="2020",
        quality="1080p",
        type="series",
        image_url=f"http://new.circleftp.net:5000/uploads/p{post_id}.jpg",
        image_filename=f"p{post_id}.jpg",
        categories=["TV Series"],
    )


def _add_title(session, name, *, year=None, kind=TitleKind.TV, created_at=None):
    title = Title(kind=kind, name=name, year=year)
    if created_at is not None:
        title.created_at = created_at
    session.add(title)
    session.flush()
    return title


def _add_episode(
    session,
    title,
    number,
    *,
    status=EpisodeStatus.AVAILABLE,
    watched_at=None,
    progress_seconds=0,
    runtime_seconds=None,
):
    episode = Episode(
        title_id=title.id,
        season_number=1,
        number=number,
        name=f"ep{number}",
        status=status,
        watched_at=watched_at,
        progress_seconds=progress_seconds,
        runtime_seconds=runtime_seconds,
    )
    session.add(episode)
    session.flush()
    return episode


def _names(payload):
    return [t["name"] for t in payload]


# ------------------------------------------------------------- unified search


def test_unified_search_groups_library_and_remote(client, monkeypatch):
    session = get_session_factory()()
    try:
        base = datetime(2026, 1, 1, tzinfo=timezone.utc)
        _add_title(session, "The Darkest Hour", created_at=base)
        _add_title(session, "Dark Matter", created_at=base + timedelta(days=1))
        dark = _add_title(session, "Dark", created_at=base + timedelta(days=2))
        _add_title(session, "Light", created_at=base + timedelta(days=3))
        session.commit()
    finally:
        session.close()

    async def fake_search(query, client=None):
        assert query == "dark"
        return [_post(i, f"Remote Dark {i}") for i in range(1, 11)]

    monkeypatch.setattr(sources_api, "search_posts", fake_search)
    r = client.get("/api/search", params={"q": "dark"})
    assert r.status_code == 200, r.text
    body = r.json()
    # Library: starts-with first, then name asc; limit 8; case-insensitive.
    assert _names(body["library"]) == ["Dark", "Dark Matter", "The Darkest Hour"]
    assert body["library"][0]["id"] == dark.id
    assert body["library"][0]["genres"] == []
    assert body["library"][0]["rating"] is None
    # Remote: top 8 of the posts results, PostSummaryOut fields unchanged.
    assert [p["post_id"] for p in body["remote"]] == [1, 2, 3, 4, 5, 6, 7, 8]
    assert body["remote"][0] == {
        "post_id": 1,
        "name": "Remote Dark 1",
        "year": "2020",
        "quality": "1080p",
        "type": "series",
        "image_url": "http://new.circleftp.net:5000/uploads/p1.jpg",
        "image_filename": "p1.jpg",
        "categories": ["TV Series"],
    }
    assert body["remote_error"] is None


def test_unified_search_remote_error_still_returns_library(client, monkeypatch):
    session = get_session_factory()()
    try:
        _add_title(session, "Dark")
        session.commit()
    finally:
        session.close()

    async def boom(query, client=None):
        raise RuntimeError("upstream down")

    monkeypatch.setattr(sources_api, "search_posts", boom)
    r = client.get("/api/search", params={"q": "dark"})
    assert r.status_code == 200, r.text
    body = r.json()
    assert _names(body["library"]) == ["Dark"]
    assert body["remote"] == []
    assert "upstream down" in body["remote_error"]


def test_unified_search_short_query_is_400(client, monkeypatch):
    async def explode(query, client=None):  # pragma: no cover - must not run
        raise AssertionError("remote search must not run for q<2")

    monkeypatch.setattr(sources_api, "search_posts", explode)
    for params in ({"q": "a"}, {"q": "  a "}, {"q": "  "}, {}):
        r = client.get("/api/search", params=params)
        assert r.status_code == 400, (params, r.text)


# --------------------------------------------------------- titles filter/sort


@pytest.fixture()
def seeded_titles(client):
    """Four titles covering the filter matrix, with staggered created_at
    (recent order = Delta, Charlie, Bravo, Alpha) and mixed-case names."""
    session = get_session_factory()()
    try:
        base = datetime(2026, 1, 1, tzinfo=timezone.utc)
        watched_at = datetime(2026, 6, 1, tzinfo=timezone.utc)
        alpha = _add_title(session, "alpha", year=1999, created_at=base)
        bravo = _add_title(
            session, "Bravo", year=None, created_at=base + timedelta(days=1)
        )
        charlie = _add_title(
            session, "Charlie", year=2001, created_at=base + timedelta(days=2)
        )
        delta = _add_title(
            session, "Delta", year=2020, created_at=base + timedelta(days=3)
        )
        # alpha: no episodes at all (zero watched).
        # Bravo: one watched episode (status stays download lifecycle).
        _add_episode(session, bravo, 1, watched_at=watched_at)
        # Charlie: downloaded, nothing watched.
        _add_episode(session, charlie, 1, status=EpisodeStatus.DOWNLOADED)
        # Delta: downloaded AND watched.
        _add_episode(
            session,
            delta,
            1,
            status=EpisodeStatus.DOWNLOADED,
            watched_at=watched_at,
        )
        session.commit()
        return {
            "alpha": alpha.id,
            "bravo": bravo.id,
            "charlie": charlie.id,
            "delta": delta.id,
        }
    finally:
        session.close()


def test_titles_filter_unwatched_and_downloaded(client, seeded_titles):
    all_titles = client.get("/api/titles").json()
    assert set(_names(all_titles)) == {"alpha", "Bravo", "Charlie", "Delta"}

    unwatched = client.get("/api/titles", params={"filter": "unwatched"}).json()
    # Zero episodes with watched_at set: alpha (none) + Charlie
    # (downloaded but unwatched). Bravo/Delta have a watched episode.
    assert set(_names(unwatched)) == {"alpha", "Charlie"}

    downloaded = client.get("/api/titles", params={"filter": "downloaded"}).json()
    assert set(_names(downloaded)) == {"Charlie", "Delta"}

    explicit_all = client.get("/api/titles", params={"filter": "all"}).json()
    assert set(_names(explicit_all)) == set(_names(all_titles))


def test_titles_filter_invalid_is_400(client, seeded_titles):
    r = client.get("/api/titles", params={"filter": "bogus"})
    assert r.status_code == 400, r.text


def test_titles_sort_orders_and_default_recent(client, seeded_titles):
    # Absent sort preserves the current default: created_at desc.
    recent = client.get("/api/titles").json()
    assert _names(recent) == ["Delta", "Charlie", "Bravo", "alpha"]
    explicit = client.get("/api/titles", params={"sort": "recent"}).json()
    assert _names(explicit) == _names(recent)

    az = client.get("/api/titles", params={"sort": "az"}).json()
    assert _names(az) == ["alpha", "Bravo", "Charlie", "Delta"]

    year_desc = client.get("/api/titles", params={"sort": "year_desc"}).json()
    assert [t["year"] for t in year_desc] == [2020, 2001, 1999, None]

    year_asc = client.get("/api/titles", params={"sort": "year_asc"}).json()
    assert [t["year"] for t in year_asc] == [1999, 2001, 2020, None]


def test_titles_sort_invalid_is_400(client, seeded_titles):
    r = client.get("/api/titles", params={"sort": "bogus"})
    assert r.status_code == 400, r.text


def test_titles_filter_and_sort_combine(client, seeded_titles):
    r = client.get("/api/titles", params={"filter": "downloaded", "sort": "az"})
    assert r.status_code == 200, r.text
    assert _names(r.json()) == ["Charlie", "Delta"]
    # kind + q still compose with the new params.
    r = client.get(
        "/api/titles",
        params={"filter": "unwatched", "sort": "az", "q": "a", "kind": "tv"},
    )
    assert _names(r.json()) == ["alpha", "Charlie"]


# -------------------------------------------------------------- home fraction


def test_home_progress_fraction_math(client):
    session = get_session_factory()()
    try:
        watched_at = datetime(2026, 6, 1, tzinfo=timezone.utc)

        def started_title(name, *, runtime, progress):
            title = _add_title(session, name)
            _add_episode(
                session, title, 1, watched_at=watched_at, runtime_seconds=runtime
            )
            _add_episode(
                session,
                title,
                2,
                progress_seconds=progress,
                runtime_seconds=runtime,
            )
            return title.id

        half = started_title("Half", runtime=2700, progress=1350)
        unknown = started_title("UnknownRuntime", runtime=None, progress=600)
        clamped = started_title("Clamped", runtime=100, progress=9999)
        zero = started_title("ZeroRuntime", runtime=0, progress=10)
        session.commit()
    finally:
        session.close()

    home = client.get("/api/home").json()
    by_title = {item["title"]["id"]: item for item in home["continue_watching"]}
    assert set(by_title) == {half, unknown, clamped, zero}

    assert by_title[half]["runtime_seconds"] == 2700
    assert by_title[half]["progress_fraction"] == 0.5
    assert by_title[half]["episode"]["runtime_seconds"] == 2700

    assert by_title[unknown]["runtime_seconds"] is None
    assert by_title[unknown]["progress_fraction"] is None

    assert by_title[clamped]["runtime_seconds"] == 100
    assert by_title[clamped]["progress_fraction"] == 1.0

    assert by_title[zero]["runtime_seconds"] == 0
    assert by_title[zero]["progress_fraction"] is None
