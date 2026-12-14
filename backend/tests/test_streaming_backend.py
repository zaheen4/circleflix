"""TitleOut aggregates + playlist-play endpoint (offline)."""

import sys
import time
from datetime import datetime, timezone
from pathlib import Path

from sqlalchemy import event

from app.db import get_engine, open_session
from app.downloads.worker import dest_path_for
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
    TitleKind,
)
from test_downloads import _harness
from test_playback import (
    SpawnRecorder,
    _capture_startfile,
    _install_service,
    _make_app,
    _which,
)


def _watched_at(year, month, day=1):
    return datetime(year, month, day, tzinfo=timezone.utc)


def _seed_aggregates_library(settings, library_root):
    """Alpha (2 watched/4 total/2 downloaded), Beta movie (0/1/0),
    Gamma (no episodes). Returns {name: (title_id, [episode_ids])}."""
    session = open_session(settings)
    try:
        alpha = Title(kind=TitleKind.TV, name="Alpha Show", year=2020, genres=["Drama"])
        beta = Title(
            kind=TitleKind.MOVIE, name="Beta Movie", year=2021, genres=["Comedy"]
        )
        gamma = Title(kind=TitleKind.TV, name="Gamma Show", year=2022)
        session.add_all([alpha, beta, gamma])
        session.flush()

        def ep(title, number, *, status=EpisodeStatus.AVAILABLE, watched=None):
            episode = Episode(
                title_id=title.id,
                season_number=1,
                number=number,
                name=f"Ep {number}",
                filename=f"ep{number}.mkv",
                file_url="http://ftp6.example/ep.mkv",
                size_bytes=1000,
                status=status,
                watched_at=watched,
            )
            session.add(episode)
            session.flush()
            return episode

        a_ids = [
            ep(
                alpha, 1, status=EpisodeStatus.DOWNLOADED, watched=_watched_at(2026, 1)
            ).id,
            ep(alpha, 2, watched=_watched_at(2026, 6, 15)).id,
            ep(alpha, 3, status=EpisodeStatus.DOWNLOADED).id,
            ep(alpha, 4).id,
        ]
        b_ids = [ep(beta, 1).id]
        for title, ep_id in (
            (alpha, a_ids[0]),
            (alpha, a_ids[2]),
        ):
            episode = session.get(Episode, ep_id)
            dest = dest_path_for(library_root, title, episode)
            session.add(
                DownloadJob(
                    episode_id=ep_id,
                    title_id=title.id,
                    url=episode.file_url,
                    dest_path=str(dest),
                    status=DownloadJobStatus.COMPLETE,
                    total_bytes=1000,
                )
            )
        session.commit()
        return {
            "Alpha Show": (alpha.id, a_ids),
            "Beta Movie": (beta.id, b_ids),
            "Gamma Show": (gamma.id, []),
        }
    finally:
        session.close()


def _by_name(titles, name):
    return next(t for t in titles if t["name"] == name)


def test_title_aggregates_list_and_detail(tmp_path):
    with _harness(tmp_path) as h:
        seeded = _seed_aggregates_library(h.settings, h.settings.library_path)
        titles = h.client.get("/api/titles").json()
        alpha = _by_name(titles, "Alpha Show")
        assert alpha["watched_episodes"] == 2
        assert alpha["total_episodes"] == 4
        assert alpha["downloaded_episodes"] == 2
        assert alpha["last_watched_at"] is not None
        assert alpha["last_watched_at"].startswith("2026-06-15")
        beta = _by_name(titles, "Beta Movie")
        assert (
            beta["watched_episodes"],
            beta["total_episodes"],
            beta["downloaded_episodes"],
            beta["last_watched_at"],
        ) == (0, 1, 0, None)
        gamma = _by_name(titles, "Gamma Show")
        assert (
            gamma["watched_episodes"],
            gamma["total_episodes"],
            gamma["downloaded_episodes"],
            gamma["last_watched_at"],
        ) == (0, 0, 0, None)

        detail = h.client.get(f"/api/titles/{seeded['Alpha Show'][0]}").json()
        assert detail["watched_episodes"] == 2
        assert detail["total_episodes"] == 4
        assert detail["downloaded_episodes"] == 2
        assert detail["last_watched_at"].startswith("2026-06-15")
        assert len(detail["episodes"]) == 4

        # Home payloads carry aggregates too.
        home = h.client.get("/api/home").json()
        recent = _by_name(home["recently_added"], "Alpha Show")
        assert recent["watched_episodes"] == 2 and recent["total_episodes"] == 4


def test_title_aggregates_list_uses_single_grouped_episode_query(tmp_path):
    with _harness(tmp_path) as h:
        _seed_aggregates_library(h.settings, h.settings.library_path)
        engine = get_engine(h.settings)
        statements = []

        def _count(conn, cursor, statement, parameters, context, executemany):
            if "FROM episodes" in statement and statement.strip().upper().startswith(
                "SELECT"
            ):
                statements.append(statement)

        event.listen(engine, "before_cursor_execute", _count)
        try:
            r = h.client.get("/api/titles")
        finally:
            event.remove(engine, "before_cursor_execute", _count)
        assert r.status_code == 200, r.text
        # One grouped aggregate query for the whole page — no per-title
        # episode queries (N+1) even with multiple titles seeded.
        assert len(statements) == 1, statements


def test_patch_title_returns_aggregates(tmp_path):
    with _harness(tmp_path) as h:
        seeded = _seed_aggregates_library(h.settings, h.settings.library_path)
        title_id = seeded["Beta Movie"][
            0
        ]  # no downloadable candidate side effects asserted
        r = h.client.patch(
            f"/api/titles/{title_id}", json={"auto_download_next": False}
        )
        assert r.status_code == 200, r.text
        body = r.json()
        assert body["auto_download_next"] is False
        assert body["total_episodes"] == 1
        assert body["watched_episodes"] == 0
        assert body["downloaded_episodes"] == 0
        assert body["last_watched_at"] is None


# --------------------------------------------------------------- playlist API


def _seed_playlist_library(settings, library_root):
    """One TV title: ep1 downloaded, ep2 available, ep3+ep4 downloaded
    (files written under the library). Plus a second title for 409s."""
    session = open_session(settings)
    try:
        title = Title(kind=TitleKind.TV, name="Playlist Show", year=2020)
        other = Title(kind=TitleKind.TV, name="Other Show", year=2020)
        session.add_all([title, other])
        session.flush()
        ids = []
        for number, downloaded in ((1, True), (2, False), (3, True), (4, True)):
            ep = Episode(
                title_id=title.id,
                season_number=1,
                number=number,
                name=f"Ep {number}",
                filename=f"ep{number}.mkv",
                file_url="http://ftp6.example/ep.mkv",
                size_bytes=1000,
                status=(
                    EpisodeStatus.DOWNLOADED if downloaded else EpisodeStatus.AVAILABLE
                ),
            )
            session.add(ep)
            session.flush()
            ids.append(ep.id)
            if downloaded:
                dest = dest_path_for(library_root, title, ep)
                dest.parent.mkdir(parents=True, exist_ok=True)
                dest.write_bytes(b"fake-mkv")
                session.add(
                    DownloadJob(
                        episode_id=ep.id,
                        title_id=title.id,
                        url=ep.file_url,
                        dest_path=str(dest),
                        status=DownloadJobStatus.COMPLETE,
                        total_bytes=1000,
                    )
                )
        other_ep = Episode(
            title_id=other.id,
            season_number=1,
            number=1,
            name="Other Ep",
            filename="other.mkv",
            file_url="http://ftp6.example/o.mkv",
            size_bytes=1000,
            status=EpisodeStatus.DOWNLOADED,
        )
        session.add(other_ep)
        session.flush()
        dest = dest_path_for(library_root, other, other_ep)
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(b"fake-mkv")
        session.add(
            DownloadJob(
                episode_id=other_ep.id,
                title_id=other.id,
                url=other_ep.file_url,
                dest_path=str(dest),
                status=DownloadJobStatus.COMPLETE,
                total_bytes=1000,
            )
        )
        session.commit()
        return title.id, ids, other.id, other_ep.id
    finally:
        session.close()


def test_playlist_play_vlc_downloaded_only_in_order(tmp_path):
    app, settings = _make_app(tmp_path, player="vlc")
    title_id, eps, _other_id, _other_ep = _seed_playlist_library(
        settings, settings.library_path
    )
    recorder = SpawnRecorder()
    _install_service(app, settings, recorder, which_fn=_which)
    try:
        from fastapi.testclient import TestClient

        with TestClient(app) as client:
            r = client.post(
                "/api/playlists/play",
                json={"title_id": title_id, "from_episode_id": eps[0]},
            )
            assert r.status_code == 200, r.text
            body = r.json()
            assert body["mode"] == "vlc"
            assert body["episode_ids"] == [eps[0], eps[2], eps[3]]
            assert body["player_episodes_started"] == 3
            argv = recorder.calls[0]
            sep = argv.index("--")
            tail = argv[sep + 1 :]
            assert [Path(p).name for p in tail] == ["ep1.mkv", "ep3.mkv", "ep4.mkv"]
            time.sleep(0.1)
            active = client.get("/api/playback/active").json()["session"]
            assert active["playlist_episode_ids"] == [eps[0], eps[2], eps[3]]
            assert active["playlist_index"] == 0
            assert active["episode_id"] == eps[0]
            recorder.procs[0].exit()
    finally:
        from app.db import reset_engine

        reset_engine()


def test_playlist_play_guards(tmp_path):
    app, settings = _make_app(tmp_path, player="vlc")
    title_id, eps, other_id, other_ep = _seed_playlist_library(
        settings, settings.library_path
    )
    recorder = SpawnRecorder()
    _install_service(app, settings, recorder, which_fn=_which)
    try:
        from fastapi.testclient import TestClient

        with TestClient(app) as client:
            # Episode belongs to a different title -> 409.
            r = client.post(
                "/api/playlists/play",
                json={"title_id": title_id, "from_episode_id": other_ep},
            )
            assert r.status_code == 409, r.text
            # From-episode not downloaded -> 409.
            r = client.post(
                "/api/playlists/play",
                json={"title_id": title_id, "from_episode_id": eps[1]},
            )
            assert r.status_code == 409, r.text
            # Unknown title / episode -> 404.
            r = client.post(
                "/api/playlists/play",
                json={"title_id": 99999, "from_episode_id": eps[0]},
            )
            assert r.status_code == 404, r.text
            r = client.post(
                "/api/playlists/play",
                json={"title_id": title_id, "from_episode_id": 99999},
            )
            assert r.status_code == 404, r.text
            assert recorder.calls == []
    finally:
        from app.db import reset_engine

        reset_engine()


def test_playlist_play_lan_mode_403(tmp_path, monkeypatch):
    app, settings = _make_app(tmp_path, player="vlc")
    title_id, eps, _o, _oe = _seed_playlist_library(settings, settings.library_path)
    recorder = SpawnRecorder()
    _install_service(app, settings, recorder, which_fn=_which)
    monkeypatch.setattr(settings, "lan", True)
    try:
        from fastapi.testclient import TestClient

        with TestClient(app) as client:
            r = client.post(
                "/api/playlists/play",
                json={"title_id": title_id, "from_episode_id": eps[0]},
            )
            assert r.status_code == 403, r.text
            assert recorder.calls == []
    finally:
        from app.db import reset_engine

        reset_engine()


def test_playlist_play_fallback_mode(tmp_path, monkeypatch):
    started = _capture_startfile(monkeypatch)
    app, settings = _make_app(tmp_path, player="none")
    title_id, eps, _o, _oe = _seed_playlist_library(settings, settings.library_path)
    recorder = SpawnRecorder()
    _install_service(app, settings, recorder, which_fn=_which)
    try:
        from fastapi.testclient import TestClient

        with TestClient(app) as client:
            r = client.post(
                "/api/playlists/play",
                json={"title_id": title_id, "from_episode_id": eps[2]},
            )
            assert r.status_code == 200, r.text
            body = r.json()
            assert body["mode"] == "fallback"
            assert body["episode_ids"] == [eps[2], eps[3]]
            assert body["player_episodes_started"] == 1
            if sys.platform.startswith("win"):
                assert len(started) == 1
                assert Path(started[0]).name == "ep3.mkv"
                assert recorder.calls == []
            else:
                assert len(recorder.calls) == 1
                assert recorder.calls[0][0] == "xdg-open"
                assert recorder.calls[0][1].endswith("ep3.mkv")
    finally:
        from app.db import reset_engine

        reset_engine()
