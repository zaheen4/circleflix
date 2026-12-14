"""Lazy auto-enrichment on title open (backend).

All offline: TVmaze show/episodes + still downloads are monkeypatched
fakes. Background tasks are awaited by polling the detail endpoint with
threading events (no sleeps >0.2s in the fakes).
"""

import threading
import time
from types import SimpleNamespace

from app.api import library as library_api
from app.db import get_session_factory
from app.metadata.matcher import EpisodeMeta, MetadataCandidate
from app.models import Episode, Title, TitleKind


def _seed_tv(*, genres=None, runtime=None, tvmaze_id=1871, name="Mr. Robot"):
    session = get_session_factory()()
    try:
        title = Title(
            kind=TitleKind.TV,
            name=name,
            year=2015,
            genres=list(genres or []),
            tvmaze_id=tvmaze_id,
        )
        session.add(title)
        session.flush()
        session.add_all(
            [
                Episode(
                    title_id=title.id,
                    season_number=1,
                    number=1,
                    name="file1",
                    runtime_seconds=runtime,
                ),
                Episode(title_id=title.id, season_number=1, number=2, name="file2"),
            ]
        )
        session.commit()
        return title.id
    finally:
        session.close()


def _seed_movie(*, genres=None):
    session = get_session_factory()()
    try:
        title = Title(
            kind=TitleKind.MOVIE,
            name="Some Movie",
            year=2020,
            genres=list(genres or []),
        )
        session.add(title)
        session.flush()
        session.add(
            Episode(title_id=title.id, season_number=1, number=1, name="movie-file")
        )
        session.commit()
        return title.id
    finally:
        session.close()


EPISODE_METAS = [
    EpisodeMeta(
        season=1,
        number=1,
        name="eps1.0",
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
]


def _patch_upstream(monkeypatch, *, episodes_impl=None):
    """Patch TVmaze show/episodes + still download; return call counters."""
    calls = {"show": [], "episodes": [], "thumbs": []}

    async def fake_show(show_id, client=None, **kwargs):
        calls["show"].append(show_id)
        return MetadataCandidate(
            external_source="tvmaze",
            external_id=int(show_id),
            name="Mr. Robot",
            year=2015,
            genres=["Drama", "Science-Fiction"],
            rating=8.6,
        )

    async def fake_episodes(show_id, client=None, **kwargs):
        calls["episodes"].append(show_id)
        if episodes_impl is not None:
            return await episodes_impl(show_id)
        return list(EPISODE_METAS)

    async def fake_thumb(image_url, external_id, client=None, **kwargs):
        calls["thumbs"].append(external_id)
        return f"data/posters/ep-{external_id}.jpg"

    monkeypatch.setattr(library_api, "tvmaze_show", fake_show)
    monkeypatch.setattr(library_api, "tvmaze_episodes", fake_episodes)
    monkeypatch.setattr(library_api, "download_episode_thumb", fake_thumb)
    return calls


def _wait_for_complete(client, title_id, timeout=5.0):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        r = client.get(f"/api/titles/{title_id}")
        assert r.status_code == 200, r.text
        last = r.json()
        if last["metadata_complete"]:
            return last
        time.sleep(0.02)
    raise AssertionError(f"title {title_id} never became complete; last={last}")


# --------------------------------------------------------- metadata_complete


def test_metadata_complete_list_and_detail(client):
    movie_id = _seed_movie(genres=["Drama"])
    tv_no_runtime = _seed_tv(genres=["Drama"], name="No Runtime Show")
    tv_with_runtime = _seed_tv(genres=["Drama"], runtime=2700, name="Has Runtime")
    tv_no_genres = _seed_tv(genres=[], runtime=2700, name="No Genres")
    _seed_movie(genres=[])

    r = client.get("/api/titles")
    assert r.status_code == 200, r.text
    by_id = {t["id"]: t for t in r.json()}
    assert by_id[movie_id]["metadata_complete"] is True
    assert by_id[tv_no_runtime]["metadata_complete"] is False
    assert by_id[tv_with_runtime]["metadata_complete"] is True
    assert by_id[tv_no_genres]["metadata_complete"] is False

    for title_id, expected in [
        (movie_id, True),
        (tv_no_runtime, False),
        (tv_with_runtime, True),
        (tv_no_genres, False),
    ]:
        detail = client.get(f"/api/titles/{title_id}").json()
        assert detail["metadata_complete"] is expected, (title_id, detail)


# ------------------------------------------------------------------- endpoint


def test_enrich_unknown_title_404(client):
    r = client.post("/api/titles/999999/enrich")
    assert r.status_code == 404


def test_enrich_no_tvmaze_match_409(client):
    title_id = _seed_tv(tvmaze_id=None, genres=[])
    r = client.post(f"/api/titles/{title_id}/enrich")
    assert r.status_code == 409, r.text
    assert r.json()["detail"] == "title has no TVmaze match yet"


def test_enrich_already_complete_zero_upstream(client, monkeypatch):
    title_id = _seed_tv(genres=["Drama"], runtime=2700)
    calls = _patch_upstream(monkeypatch)

    r = client.post(f"/api/titles/{title_id}/enrich")
    assert r.status_code == 202, r.text
    assert r.json() == {"status": "already_complete"}
    assert calls == {"show": [], "episodes": [], "thumbs": []}


def test_enrich_scheduled_fills_runtime_genres_and_stills(client, monkeypatch):
    title_id = _seed_tv(genres=[])
    calls = _patch_upstream(monkeypatch)

    r = client.post(f"/api/titles/{title_id}/enrich")
    assert r.status_code == 202, r.text
    assert r.json() == {"status": "scheduled"}

    detail = _wait_for_complete(client, title_id)
    eps = {e["number"]: e for e in detail["episodes"]}
    assert eps[1]["runtime_seconds"] == 2700
    assert eps[1]["thumb_relpath"] == "data/posters/ep-501.jpg"
    assert eps[2]["runtime_seconds"] == 1800
    assert detail["genres"] == ["Drama", "Science-Fiction"]
    assert detail["rating"] == 8.6
    assert calls["show"] == [1871]
    assert calls["episodes"] == [1871]
    assert calls["thumbs"] == [501]
    assert title_id not in library_api._enrich_tasks


def test_enrich_concurrent_same_title_already_running_single_upstream(
    client, monkeypatch
):
    title_id = _seed_tv(genres=[])
    started = threading.Event()
    release = threading.Event()

    async def blocking_episodes(show_id):
        started.set()
        while not release.is_set():
            await _sleep_zero()
        return list(EPISODE_METAS)

    async def _sleep_zero():
        import asyncio

        await asyncio.sleep(0.01)

    calls = _patch_upstream(monkeypatch, episodes_impl=blocking_episodes)

    r1 = client.post(f"/api/titles/{title_id}/enrich")
    assert r1.status_code == 202, r1.text
    assert r1.json() == {"status": "scheduled"}

    assert started.wait(timeout=5.0), "episodes fetch never started"
    r2 = client.post(f"/api/titles/{title_id}/enrich")
    assert r2.status_code == 202, r2.text
    assert r2.json() == {"status": "already_running"}

    release.set()
    _wait_for_complete(client, title_id)
    assert calls["episodes"] == [1871]
    assert calls["show"] == [1871]


def test_enrich_different_title_queues_behind_global_lock(client, monkeypatch):
    first_id = _seed_tv(genres=[], name="First Show")
    second_id = _seed_tv(genres=[], tvmaze_id=1872, name="Second Show")
    started = threading.Event()
    release = threading.Event()

    async def blocking_first(show_id):
        if int(show_id) == 1871:
            started.set()
            while not release.is_set():
                import asyncio

                await asyncio.sleep(0.01)
        return list(EPISODE_METAS)

    calls = _patch_upstream(monkeypatch, episodes_impl=blocking_first)

    r1 = client.post(f"/api/titles/{first_id}/enrich")
    assert r1.json() == {"status": "scheduled"}
    assert started.wait(timeout=5.0)

    r2 = client.post(f"/api/titles/{second_id}/enrich")
    assert r2.status_code == 202, r2.text
    assert r2.json() == {"status": "scheduled"}
    time.sleep(0.1)
    assert calls["episodes"] == [1871]  # second title waits on the global lock

    release.set()
    _wait_for_complete(client, first_id)
    _wait_for_complete(client, second_id)
    assert calls["episodes"] == [1871, 1872]


def test_enrich_downloads_busy_skips_without_upstream(client, monkeypatch):
    title_id = _seed_tv(genres=[])
    calls = _patch_upstream(monkeypatch)
    client.app.state.download_worker = SimpleNamespace(is_idle=False)

    r = client.post(f"/api/titles/{title_id}/enrich")
    assert r.status_code == 202, r.text
    assert r.json() == {"status": "skipped_busy"}
    time.sleep(0.1)
    assert calls == {"show": [], "episodes": [], "thumbs": []}
    assert title_id not in library_api._enrich_tasks


def test_enrich_low_battery_skips_without_upstream(client, monkeypatch):
    title_id = _seed_tv(genres=[])
    calls = _patch_upstream(monkeypatch)
    monkeypatch.setattr(library_api, "read_battery", lambda *a, **k: (10, True))

    r = client.post(f"/api/titles/{title_id}/enrich")
    assert r.status_code == 202, r.text
    assert r.json() == {"status": "skipped_battery"}
    time.sleep(0.1)
    assert calls == {"show": [], "episodes": [], "thumbs": []}
    assert title_id not in library_api._enrich_tasks
