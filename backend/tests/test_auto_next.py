"""Task 3: keep-next-episode-ready automation (offline fakes only)."""

import time

from app.db import open_session
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
    TitleKind,
)
from test_downloads import ACTIVE_SCRIPT, FakeAria2, _harness, _wait_for


def _seed_title(settings, episodes, *, kind="tv", auto=False, name="Mr. Robot"):
    """episodes: list of dicts {season, number, status, size, downloaded_job}."""
    session = open_session(settings)
    try:
        title = Title(
            kind=TitleKind.TV if kind == "tv" else TitleKind.MOVIE,
            name=name,
            year=2015,
            auto_download_next=auto,
        )
        session.add(title)
        session.flush()
        ids = []
        for spec in episodes:
            ep = Episode(
                title_id=title.id,
                season_number=spec.get("season", 1),
                number=spec.get("number", 1),
                name=spec.get("name", f"Episode {spec.get('number', 1)}"),
                filename=spec.get("filename", f"s01e{spec.get('number', 1):02d}.mkv"),
                file_url=spec.get("file_url", "http://ftp6.example/ep.mkv"),
                size_bytes=spec.get("size", 1000),
                status=spec.get("status", EpisodeStatus.AVAILABLE),
            )
            session.add(ep)
            session.flush()
            if spec.get("downloaded_job"):
                session.add(DownloadJob(
                    episode_id=ep.id,
                    title_id=title.id,
                    url=ep.file_url,
                    dest_path=f"/tmp/library/{ep.filename}",
                    status=DownloadJobStatus.COMPLETE,
                    total_bytes=ep.size_bytes,
                ))
            ids.append(ep.id)
        session.commit()
        return title.id, ids
    finally:
        session.close()


def _job_episode_ids(client):
    return [j["episode_id"] for j in client.get("/api/downloads").json()]


def test_patch_enable_enqueues_first_unwatched(tmp_path):
    # ACTIVE_SCRIPT keeps ep1 downloading (no completion cascade), so
    # the buffer-1 invariant is directly observable.
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        title_id, eps = _seed_title(h.settings, [
            {"number": 1}, {"number": 2}, {"number": 3},
        ])
        r = h.client.patch(
            f"/api/titles/{title_id}", json={"auto_download_next": True}
        )
        assert r.status_code == 200, r.text
        assert r.json()["auto_download_next"] is True
        _wait_for(lambda: eps[0] in _job_episode_ids(h.client) or None)
        assert _job_episode_ids(h.client) == [eps[0]]
        time.sleep(0.2)
        assert _job_episode_ids(h.client) == [eps[0]]  # buffer is 1 only


def test_patch_unknown_title_404_and_toggle_off_no_enqueue(tmp_path):
    with _harness(tmp_path) as h:
        r = h.client.patch("/api/titles/99999", json={"auto_download_next": True})
        assert r.status_code == 404, r.text
        title_id, eps = _seed_title(h.settings, [{"number": 1}])
        r = h.client.patch(
            f"/api/titles/{title_id}", json={"auto_download_next": False}
        )
        assert r.status_code == 200, r.text
        assert r.json()["auto_download_next"] is False
        time.sleep(0.2)
        assert _job_episode_ids(h.client) == []


def test_watched_toggle_triggers_next_episode(tmp_path):
    with _harness(tmp_path) as h:
        title_id, eps = _seed_title(h.settings, [
            {"number": 1, "status": EpisodeStatus.DOWNLOADED, "downloaded_job": True},
            {"number": 2},
            {"number": 3},
        ], auto=True)
        r = h.client.post(f"/api/episodes/{eps[0]}/watched", json={"watched": True})
        assert r.status_code == 200, r.text
        _wait_for(lambda: eps[1] in _job_episode_ids(h.client) or None)
        # Only ep2 was auto-enqueued (plus the seeded complete ep1 job).
        assert eps[2] not in _job_episode_ids(h.client)


def test_watched_toggle_off_and_unwatch_do_not_enqueue(tmp_path):
    with _harness(tmp_path) as h:
        title_id, eps = _seed_title(h.settings, [
            {"number": 1, "status": EpisodeStatus.DOWNLOADED, "downloaded_job": True},
            {"number": 2},
        ], auto=False)
        r = h.client.post(f"/api/episodes/{eps[0]}/watched", json={"watched": True})
        assert r.status_code == 200, r.text
        time.sleep(0.3)
        jobs = h.client.get("/api/downloads").json()
        assert [j["episode_id"] for j in jobs] == [eps[0]]  # only seeded complete
        r = h.client.post(f"/api/episodes/{eps[0]}/watched", json={"watched": False})
        assert r.status_code == 200, r.text
        time.sleep(0.2)
        assert len(h.client.get("/api/downloads").json()) == 1


def test_completion_hook_enqueues_buffer_next(tmp_path):
    with _harness(tmp_path) as h:
        title_id, eps = _seed_title(h.settings, [
            {"number": 1}, {"number": 2},
        ], auto=True)
        created = h.client.post("/api/downloads", json={"episode_ids": [eps[0]]})
        assert created.status_code == 201, created.text
        _wait_for(lambda: eps[1] in _job_episode_ids(h.client) or None)
        jobs = {j["episode_id"]: j for j in h.client.get("/api/downloads").json()}
        assert jobs[eps[0]]["status"] == "complete"


def test_bulk_season_watched_triggers_once_after_bulk(tmp_path):
    with _harness(tmp_path) as h:
        title_id, eps = _seed_title(h.settings, [
            {"season": 1, "number": 1, "status": EpisodeStatus.DOWNLOADED,
             "downloaded_job": True},
            {"season": 1, "number": 2},
            {"season": 2, "number": 1, "filename": "s02e01.mkv"},
        ], auto=True)
        r = h.client.post(
            f"/api/titles/{title_id}/seasons/1/watched", json={"watched": True}
        )
        assert r.status_code == 200, r.text
        assert r.json()["updated"] == 2
        # Season 1 is fully watched now; first unwatched is S02E01.
        _wait_for(lambda: eps[2] in _job_episode_ids(h.client) or None)
        assert eps[1] not in _job_episode_ids(h.client)


def test_guardrail_blocked_enable_is_noop_not_error(tmp_path):
    with _harness(tmp_path, free=1) as h:
        title_id, eps = _seed_title(h.settings, [
            {"number": 1, "status": EpisodeStatus.DOWNLOADED, "downloaded_job": True},
            {"number": 2, "size": 1000},
        ])
        r = h.client.patch(
            f"/api/titles/{title_id}", json={"auto_download_next": True}
        )
        assert r.status_code == 200, r.text
        assert r.json()["auto_download_next"] is True
        time.sleep(0.3)
        jobs = h.client.get("/api/downloads").json()
        assert [j["episode_id"] for j in jobs] == [eps[0]]  # no auto job created


def test_movie_enable_enqueues_the_movie(tmp_path):
    with _harness(tmp_path) as h:
        title_id, eps = _seed_title(
            h.settings, [{"number": 1, "filename": "movie.mkv"}], kind="movie"
        )
        r = h.client.patch(
            f"/api/titles/{title_id}", json={"auto_download_next": True}
        )
        assert r.status_code == 200, r.text
        _wait_for(lambda: eps[0] in _job_episode_ids(h.client) or None)
