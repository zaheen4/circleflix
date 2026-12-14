"""Keep-next-episode-ready automation (offline fakes only)."""

import time
from datetime import datetime, timezone

from app.db import open_session
from app.downloads.auto_next import maybe_enqueue_next_episode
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
    """episodes: list of dicts {season, number, status, size, watched,
    downloaded_job, job_status}."""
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
                watched_at=(
                    datetime.now(timezone.utc) if spec.get("watched") else None
                ),
            )
            session.add(ep)
            session.flush()
            job_status = spec.get("job_status")
            if spec.get("downloaded_job") or job_status is not None:
                session.add(
                    DownloadJob(
                        episode_id=ep.id,
                        title_id=title.id,
                        url=ep.file_url,
                        dest_path=f"/tmp/library/{ep.filename}",
                        status=job_status or DownloadJobStatus.COMPLETE,
                        total_bytes=ep.size_bytes,
                    )
                )
            ids.append(ep.id)
        session.commit()
        return title.id, ids
    finally:
        session.close()


def _job_episode_ids(client):
    return [j["episode_id"] for j in client.get("/api/downloads").json()]


def _job_status_for_episode(client, episode_id):
    for job in client.get("/api/downloads").json():
        if job["episode_id"] == episode_id:
            return job["status"]
    return None


def _maybe_enqueue(h, title_id):
    """Call the sync keep-next core directly (the worker completion
    hook path) in its own session."""
    session = open_session(h.settings)
    try:
        title = session.get(Title, title_id)
        return maybe_enqueue_next_episode(
            session, title, worker=h.worker, settings=h.settings
        )
    finally:
        session.close()


def test_patch_enable_enqueues_first_unwatched(tmp_path):
    # ACTIVE_SCRIPT keeps ep1 downloading (no completion cascade), so
    # the buffer-1 invariant is directly observable.
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        title_id, eps = _seed_title(
            h.settings,
            [
                {"number": 1},
                {"number": 2},
                {"number": 3},
            ],
        )
        r = h.client.patch(f"/api/titles/{title_id}", json={"auto_download_next": True})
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
        title_id, eps = _seed_title(
            h.settings,
            [
                {
                    "number": 1,
                    "status": EpisodeStatus.DOWNLOADED,
                    "downloaded_job": True,
                },
                {"number": 2},
                {"number": 3},
            ],
            auto=True,
        )
        r = h.client.post(f"/api/episodes/{eps[0]}/watched", json={"watched": True})
        assert r.status_code == 200, r.text
        _wait_for(lambda: eps[1] in _job_episode_ids(h.client) or None)
        # Wait for ep2's (instant-fake) download to complete, so the
        # worker completion hook has run: ep2 is now the first
        # unwatched episode and is downloaded, i.e. the buffer is
        # satisfied. The old lacking-a-job rule cascaded from here
        # and enqueued ep3 (deterministically under full-suite load).
        _wait_for(
            lambda: _job_status_for_episode(h.client, eps[1]) == "complete" or None
        )
        time.sleep(0.3)  # let any completion-hook enqueue land
        assert eps[2] not in _job_episode_ids(h.client)
        # Triggering again via the completion-hook path (direct sync
        # core, repeatedly) must still be a noop: no ep3 cascade.
        assert _maybe_enqueue(h, title_id) is None
        assert _maybe_enqueue(h, title_id) is None
        time.sleep(0.2)
        # Only ep2 was auto-enqueued (plus the seeded complete ep1 job).
        assert _job_episode_ids(h.client) == [eps[0], eps[1]]


def test_watched_toggle_off_and_unwatch_do_not_enqueue(tmp_path):
    with _harness(tmp_path) as h:
        title_id, eps = _seed_title(
            h.settings,
            [
                {
                    "number": 1,
                    "status": EpisodeStatus.DOWNLOADED,
                    "downloaded_job": True,
                },
                {"number": 2},
            ],
            auto=False,
        )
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
        # ep1 already watched (seeded directly, so no watched-toggle
        # trigger fired): when its manual download completes, the
        # completion hook's candidate is ep2 (first unwatched), which
        # is available with no job, so ep2 is enqueued — and when ep2
        # then completes at once, the hook must NOT cascade to ep3,
        # because ep2 (first unwatched, downloaded) is the buffer.
        title_id, eps = _seed_title(
            h.settings,
            [
                {"number": 1, "watched": True},
                {"number": 2},
                {"number": 3},
            ],
            auto=True,
        )
        created = h.client.post("/api/downloads", json={"episode_ids": [eps[0]]})
        assert created.status_code == 201, created.text
        _wait_for(lambda: eps[1] in _job_episode_ids(h.client) or None)
        jobs = {j["episode_id"]: j for j in h.client.get("/api/downloads").json()}
        assert jobs[eps[0]]["status"] == "complete"
        _wait_for(
            lambda: _job_status_for_episode(h.client, eps[1]) == "complete" or None
        )
        time.sleep(0.3)
        assert eps[2] not in _job_episode_ids(h.client)


def test_bulk_season_watched_triggers_once_after_bulk(tmp_path):
    with _harness(tmp_path) as h:
        title_id, eps = _seed_title(
            h.settings,
            [
                {
                    "season": 1,
                    "number": 1,
                    "status": EpisodeStatus.DOWNLOADED,
                    "downloaded_job": True,
                },
                {"season": 1, "number": 2},
                {"season": 2, "number": 1, "filename": "s02e01.mkv"},
            ],
            auto=True,
        )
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
        # ep1 watched, so the candidate is ep2 and the guardrail (not
        # the downloaded-buffer barrier) is what blocks the enqueue.
        title_id, eps = _seed_title(
            h.settings,
            [
                {
                    "number": 1,
                    "status": EpisodeStatus.DOWNLOADED,
                    "downloaded_job": True,
                    "watched": True,
                },
                {"number": 2, "size": 1000},
            ],
        )
        r = h.client.patch(f"/api/titles/{title_id}", json={"auto_download_next": True})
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
        r = h.client.patch(f"/api/titles/{title_id}", json={"auto_download_next": True})
        assert r.status_code == 200, r.text
        _wait_for(lambda: eps[0] in _job_episode_ids(h.client) or None)


def test_downloaded_unwatched_candidate_noop_on_repeated_triggers(tmp_path):
    # Buffer satisfied: the first unwatched episode is already
    # downloaded, so repeated maybe_enqueue calls (e.g. repeated
    # completion-hook invocations) are noops and never cascade to
    # the following episode. Covers both downloaded signals
    # (episode status, complete job with available status) and the
    # uniform movie case (the movie itself is the candidate).
    with _harness(tmp_path) as h:
        by_status_id, by_status_eps = _seed_title(
            h.settings,
            [
                {
                    "number": 1,
                    "status": EpisodeStatus.DOWNLOADED,
                    "downloaded_job": True,
                },
                {"number": 2},
            ],
            auto=True,
            name="By Status",
        )
        by_job_id, by_job_eps = _seed_title(
            h.settings,
            [
                {"number": 1, "downloaded_job": True},  # complete job, status available
                {"number": 2},
            ],
            auto=True,
            name="By Job",
        )
        movie_id, movie_eps = _seed_title(
            h.settings,
            [
                {
                    "number": 1,
                    "filename": "movie.mkv",
                    "status": EpisodeStatus.DOWNLOADED,
                    "downloaded_job": True,
                }
            ],
            kind="movie",
            auto=True,
            name="Downloaded Movie",
        )
        seeded = [by_status_eps[0], by_job_eps[0], movie_eps[0]]
        for title_id in (by_status_id, by_job_id, movie_id):
            for _ in range(3):
                assert _maybe_enqueue(h, title_id) is None
        time.sleep(0.2)
        assert sorted(_job_episode_ids(h.client)) == sorted(seeded)
        assert by_status_eps[1] not in _job_episode_ids(h.client)
        assert by_job_eps[1] not in _job_episode_ids(h.client)


def test_queued_candidate_noop_and_available_candidate_enqueued(tmp_path):
    with _harness(tmp_path) as h:
        # Candidate (first unwatched) has a queued job -> noop, even
        # though a later episode is available: never look further.
        # The direct core does not schedule with the worker, so the
        # seeded queued job deterministically stays queued.
        queued_id, queued_eps = _seed_title(
            h.settings,
            [
                {"number": 1, "job_status": DownloadJobStatus.QUEUED},
                {"number": 2},
            ],
            auto=True,
            name="Queued Candidate",
        )
        assert _maybe_enqueue(h, queued_id) is None
        assert _maybe_enqueue(h, queued_id) is None
        assert _job_episode_ids(h.client) == [queued_eps[0]]

        # Candidate available with no job -> enqueued exactly once;
        # a second call sees the candidate's own queued job/status
        # and is a noop.
        avail_id, avail_eps = _seed_title(
            h.settings,
            [
                {"number": 1},
                {"number": 2},
            ],
            auto=True,
            name="Available Candidate",
        )
        job_id = _maybe_enqueue(h, avail_id)
        assert job_id is not None
        jobs = {j["id"]: j for j in h.client.get("/api/downloads").json()}
        assert jobs[job_id]["episode_id"] == avail_eps[0]
        assert _maybe_enqueue(h, avail_id) is None
        time.sleep(0.2)
        assert sorted(_job_episode_ids(h.client)) == sorted(
            [queued_eps[0], avail_eps[0]]
        )
