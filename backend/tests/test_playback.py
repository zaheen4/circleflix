"""Playback sessions: offline fakes only (no real vlc/mpv/xdg-open)."""

import asyncio
import os
import sys
import time

import pytest
from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app
from app.models import Episode, Title, TitleKind
from app.playback import PlaybackService, detect_player


# --------------------------------------------------------------------- fakes


class FakeProc:
    def __init__(self):
        self.returncode = None
        self.terminated = False
        self.killed = False
        self._exited = asyncio.Event()

    def terminate(self):
        self.terminated = True
        self.exit(-15)

    def kill(self):
        self.killed = True
        self.exit(-9)

    def exit(self, code=0):
        if self.returncode is None:
            self.returncode = code
        self._exited.set()

    async def wait(self):
        await self._exited.wait()
        return self.returncode


class SpawnRecorder:
    def __init__(self):
        self.calls = []
        self.procs = []

    async def __call__(self, argv):
        self.calls.append(list(argv))
        proc = FakeProc()
        self.procs.append(proc)
        return proc


def sequence_fetcher(sequence):
    items = iter(sequence)
    last = [sequence[-1]]

    async def fetch(session=None):
        try:
            value = next(items)
        except StopIteration:
            return last[0]
        last[0] = value
        return value

    return fetch


def _which(name):
    return f"/usr/bin/{name}"


def _init(tmp_path, **kwargs):
    settings = Settings(
        db_path=tmp_path / "playback.db",
        library_path=tmp_path / "library",
        **kwargs,
    )
    init_db(settings)
    return settings


def _seed_episode(progress=0, runtime=None, number=1):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=number,
            name=f"eps{number}",
            filename=f"s01e{number:02d}.mkv",
            progress_seconds=progress,
            runtime_seconds=runtime,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        return episode.id
    finally:
        session.close()


def _episode_row(episode_id):
    session = get_session_factory()()
    try:
        episode = session.get(Episode, episode_id)
        return {
            "progress": episode.progress_seconds,
            "runtime": episode.runtime_seconds,
            "watched_at": episode.watched_at,
        }
    finally:
        session.close()


def _service(
    settings,
    spawn,
    *,
    vlc_fetcher=None,
    mpv_fetcher=None,
    mime=None,
    which=_which,
    on_episode_watched=None,
    platform_name=None,
):
    return PlaybackService(
        settings,
        session_factory=lambda: get_session_factory(settings)(),
        spawn_fn=spawn,
        vlc_status_fetcher=vlc_fetcher or sequence_fetcher([(0, 1000)]),
        mpv_position_fetcher=mpv_fetcher or sequence_fetcher([(0, 1000)]),
        which_fn=which,
        mime_query_fn=mime or (lambda mimetype: ""),
        platform_name=platform_name,
        poll_interval=0.01,
        terminate_timeout=1.0,
        on_episode_watched=on_episode_watched,
    )


async def _wait_stopped(service):
    task = service.active_session.poll_task
    await asyncio.wait_for(task, timeout=3)


async def _wait_until(predicate, timeout=3.0):
    """Poll a sync predicate until true (bounded). Replaces fixed sleeps,
    which race poll completion on slower hosts (Windows CI)."""
    loop = asyncio.get_running_loop()
    deadline = loop.time() + timeout
    while loop.time() < deadline:
        if predicate():
            return
        await asyncio.sleep(0.005)
    raise AssertionError("condition not met within timeout")


def _capture_startfile(monkeypatch):
    started = []
    monkeypatch.setattr(os, "startfile", lambda p: started.append(p), raising=False)
    return started


def _media(tmp_path, name="ep.mkv"):
    path = tmp_path / name
    path.write_bytes(b"fake-mkv")
    return path


# --------------------------------------------------------------------- config


def test_settings_player_default_env_and_normalization(monkeypatch):
    assert Settings(_env_file=None).player == "auto"
    assert Settings(_env_file=None, player="VLC").player == "vlc"
    assert Settings(_env_file=None, player="bogus").player == "auto"
    monkeypatch.setenv("CIRCLEFLIX_PLAYER", "mpv")
    assert Settings(_env_file=None).player == "mpv"


def test_detect_player_modes():
    vlc_mime = lambda mimetype: "vlc.desktop"
    mpv_mime = lambda mimetype: "org.mpv.MPV.desktop"
    unknown_mime = lambda mimetype: "totem.desktop"
    assert detect_player("vlc", which_fn=_which) == ("vlc", "/usr/bin/vlc")
    assert detect_player("mpv", which_fn=_which) == ("mpv", "/usr/bin/mpv")
    assert detect_player("vlc", which_fn=lambda name: None) == (None, None)
    assert detect_player("none", which_fn=_which) == (None, None)
    assert detect_player(
        "auto", which_fn=_which, mime_query_fn=vlc_mime, platform_name="linux"
    ) == (
        "vlc",
        "/usr/bin/vlc",
    )
    assert detect_player(
        "auto", which_fn=_which, mime_query_fn=mpv_mime, platform_name="linux"
    ) == (
        "mpv",
        "/usr/bin/mpv",
    )
    assert detect_player(
        "auto", which_fn=_which, mime_query_fn=unknown_mime, platform_name="linux"
    ) == (
        None,
        None,
    )


# ---------------------------------------------------------------- service


def test_explicit_vlc_resume_argv(tmp_path):
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=500, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(settings, recorder, vlc_fetcher=sequence_fetcher([(500, 1000)]))

    async def main():
        result = await service.play(episode_id, _media(tmp_path))
        assert result.mode == "vlc"
        assert result.episode_id == episode_id
        assert result.resumed_from == 500
        argv = recorder.calls[0]
        assert argv[0] == "/usr/bin/vlc"
        assert "--start-time" in argv
        assert argv[argv.index("--start-time") + 1] == "500"
        assert any(a.startswith("--http-port=") for a in argv)
        assert any(a.startswith("--http-password=") for a in argv)
        # Independent instance: a spawn must not forward-and-exit into an
        # already-running untracked VLC (one-instance default).
        assert "--no-one-instance" in argv
        assert argv[-2:] == ["--", str(_media(tmp_path))]
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 500
    assert row["runtime"] == 1000
    assert row["watched_at"] is None


def test_auto_vlc_desktop_launches_vlc(tmp_path):
    settings = _init(tmp_path, player="auto")
    episode_id = _seed_episode(progress=0, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(
        settings, recorder, mime=lambda mt: "vlc.desktop", platform_name="linux"
    )

    async def main():
        result = await service.play(episode_id, _media(tmp_path))
        assert result.mode == "vlc"
        assert recorder.calls[0][0] == "/usr/bin/vlc"
        assert "--start-time" not in recorder.calls[0]
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())


@pytest.mark.parametrize(
    "progress,runtime",
    [(10, 1000), (29, None), (950, 1000), (920, 1000)],
)
def test_vlc_resume_omitted_outside_window(tmp_path, progress, runtime):
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=progress, runtime=runtime)
    recorder = SpawnRecorder()
    service = _service(settings, recorder)

    async def main():
        result = await service.play(episode_id, _media(tmp_path))
        assert result.mode == "vlc"
        assert result.resumed_from == 0
        assert "--start-time" not in recorder.calls[0]
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())


def test_poll_persistence_watched_at_92_percent(tmp_path):
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=0, runtime=None)
    recorder = SpawnRecorder()
    service = _service(
        settings, recorder, vlc_fetcher=sequence_fetcher([(100, 1000), (950, 1000)])
    )

    async def main():
        await service.play(episode_id, _media(tmp_path))
        await asyncio.sleep(0.05)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 950
    assert row["runtime"] == 1000
    assert row["watched_at"] is not None


def test_poll_exit_below_30_clears_progress(tmp_path):
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=500, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(settings, recorder, vlc_fetcher=sequence_fetcher([(10, 1000)]))

    async def main():
        await service.play(episode_id, _media(tmp_path))
        await asyncio.sleep(0.03)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 0
    assert row["watched_at"] is None


def test_poll_exit_mid_progress_kept_not_watched(tmp_path):
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=0, runtime=None)
    recorder = SpawnRecorder()
    service = _service(settings, recorder, vlc_fetcher=sequence_fetcher([(500, 1000)]))

    async def main():
        await service.play(episode_id, _media(tmp_path))
        await asyncio.sleep(0.03)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 500
    assert row["runtime"] == 1000
    assert row["watched_at"] is None


def test_mpv_argv_resume_and_watched(tmp_path):
    settings = _init(tmp_path, player="mpv")
    episode_id = _seed_episode(progress=200, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(
        settings, recorder, mpv_fetcher=sequence_fetcher([(100, 1000), (930, 1000)])
    )

    async def main():
        result = await service.play(episode_id, _media(tmp_path))
        assert result.mode == "mpv"
        assert result.resumed_from == 200
        argv = recorder.calls[0]
        assert argv[0] == "/usr/bin/mpv"
        assert any(a.startswith("--input-ipc-server=") for a in argv)
        # Plain integer seconds, no "s" suffix (mpv 0.42 fatally rejects
        # "--start=200s"): live-verified working form is "--start=200".
        assert "--start=200" in argv
        assert "200s" not in argv
        assert "--start" not in argv
        await asyncio.sleep(0.05)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 930
    assert row["runtime"] == 1000
    assert row["watched_at"] is not None


def test_mpv_single_play_start_arg_is_plain_seconds_1724(tmp_path):
    """Live regression: resume=1724 spawned ``--start=1724s``, which
    mpv 0.42.0 rejects fatally ("invalid time or position: '1724s'").
    The argv must carry exactly ``--start=1724`` (no trailing s)."""
    settings = _init(tmp_path, player="mpv")
    episode_id = _seed_episode(progress=1724, runtime=2823)
    recorder = SpawnRecorder()
    service = _service(settings, recorder, mpv_fetcher=sequence_fetcher([(1724, 2823)]))

    async def main():
        result = await service.play(episode_id, _media(tmp_path))
        assert result.mode == "mpv"
        assert result.resumed_from == 1724
        argv = recorder.calls[0]
        assert "--start=1724" in argv
        assert "--start=1724s" not in argv
        assert "1724s" not in argv
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 1724
    assert row["watched_at"] is None


def test_mpv_playlist_start_arg_is_plain_seconds_1724(tmp_path):
    """Same ``--start`` suffix regression on the playlist spawn path:
    resume comes from the first episode (1724s) and must be passed as
    exactly ``--start=1724``."""
    settings = _init(tmp_path, player="mpv")
    ep1 = _seed_episode(progress=1724, runtime=2823, number=1)
    ep2 = _seed_episode(progress=0, runtime=2702, number=2)
    p1 = _media(tmp_path, "a.mkv")
    p2 = _media(tmp_path, "b.mkv")
    recorder = SpawnRecorder()
    service = _service(
        settings, recorder, mpv_fetcher=sequence_fetcher([(1724, 2823, str(p1))])
    )

    async def main():
        result = await service.play_playlist([(ep1, p1), (ep2, p2)])
        assert result.mode == "mpv"
        assert result.resumed_from == 1724
        argv = recorder.calls[0]
        assert "--start=1724" in argv
        assert "--start=1724s" not in argv
        assert "1724s" not in argv
        assert argv[-2:] == [str(p1), str(p2)]
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep1)["progress"] == 1724
    assert _episode_row(ep2)["progress"] == 0


# The xdg-open spawn itself is the Linux mechanism under test; Windows
# fallback coverage lives in the platform-branched tests below it.
@pytest.mark.skipif(
    sys.platform.startswith("win"),
    reason="xdg-open fallback launch is POSIX-only by construction",
)
def test_unknown_default_falls_back_to_xdg_open(tmp_path):
    settings = _init(tmp_path, player="auto")
    episode_id = _seed_episode(progress=0, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        mime=lambda mt: "totem.desktop",
        platform_name="linux",
    )
    path = _media(tmp_path)

    async def main():
        result = await service.play(episode_id, path)
        assert result.mode == "fallback"
        assert recorder.calls == [["xdg-open", str(path)]]
        assert service.active() is None
        await service.shutdown()

    asyncio.run(main())


def test_missing_binary_and_none_fall_back(tmp_path, monkeypatch):
    started = _capture_startfile(monkeypatch)
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=500, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(settings, recorder, which=lambda name: None)
    path = _media(tmp_path)

    async def main():
        result = await service.play(episode_id, path)
        assert result.mode == "fallback"
        assert result.resumed_from == 500
        if sys.platform.startswith("win"):
            assert started == [str(path)]
            assert recorder.calls == []
        else:
            assert recorder.calls == [["xdg-open", str(path)]]

    asyncio.run(main())
    reset_engine()

    settings = _init(tmp_path / "none", player="none")
    episode_id = _seed_episode(progress=0, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(settings, recorder)

    async def main_none():
        result = await service.play(episode_id, path)
        assert result.mode == "fallback"
        if sys.platform.startswith("win"):
            assert started == [str(path), str(path)]
            assert recorder.calls == []
        else:
            assert recorder.calls == [["xdg-open", str(path)]]
        assert service.active() is None

    asyncio.run(main_none())


def test_second_play_terminates_first_and_switches_registry(tmp_path):
    settings = _init(tmp_path, player="vlc")
    first_id = _seed_episode(progress=0, runtime=None, number=1)
    second_id = _seed_episode(progress=0, runtime=None, number=2)
    recorder = SpawnRecorder()
    service = _service(settings, recorder, vlc_fetcher=sequence_fetcher([(100, 1000)]))

    async def main():
        await service.play(first_id, _media(tmp_path, "a.mkv"))
        await asyncio.sleep(0.03)
        await service.play(second_id, _media(tmp_path, "b.mkv"))
        assert recorder.procs[0].terminated is True
        assert recorder.procs[1].terminated is False
        active = service.active()
        assert active["episode_id"] == second_id
        assert active["player"] == "vlc"
        recorder.procs[1].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(first_id)["progress"] == 100
    assert _episode_row(second_id)["progress"] == 100


# ----------------------------------------------------------------- endpoints


def _make_app(tmp_path, *, player="auto"):
    settings = Settings(
        db_path=tmp_path / "pb.db",
        library_path=tmp_path / "library",
        player=player,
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
    return app, settings


def _seed_downloaded(tmp_path, *, with_file=True, progress=0, runtime=None):
    from app.downloads.worker import dest_path_for
    from app.models import DownloadJob, DownloadJobStatus

    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=1,
            name="eps1.0",
            filename="s01e01.mkv",
            progress_seconds=progress,
            runtime_seconds=runtime,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        session.refresh(title)
        derived = dest_path_for(tmp_path / "library", title, episode)
        session.add(
            DownloadJob(
                episode_id=episode.id,
                title_id=title.id,
                url="http://ftp6.example/s01e01.mkv",
                dest_path=str(derived),
                status=DownloadJobStatus.COMPLETE,
            )
        )
        session.commit()
        if with_file:
            derived.parent.mkdir(parents=True, exist_ok=True)
            derived.write_bytes(b"fake-mkv")
        return episode.id, derived
    finally:
        session.close()


def _install_service(app, settings, recorder, **kwargs):
    service = PlaybackService(
        settings,
        session_factory=lambda: get_session_factory(settings)(),
        spawn_fn=recorder,
        poll_interval=0.01,
        terminate_timeout=1.0,
        **kwargs,
    )
    app.state.playback = service
    return service


def test_play_endpoint_fallback(tmp_path, monkeypatch):
    started = _capture_startfile(monkeypatch)
    app, settings = _make_app(tmp_path, player="none")
    episode_id, derived = _seed_downloaded(tmp_path)
    recorder = SpawnRecorder()
    _install_service(app, settings, recorder)
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/play")
            assert r.status_code == 200, r.text
            assert r.json() == {
                "mode": "fallback",
                "episode_id": episode_id,
                "resumed_from": 0,
            }
            if sys.platform.startswith("win"):
                assert started == [str(derived)]
                assert recorder.calls == []
            else:
                assert recorder.calls == [["xdg-open", str(derived)]]
            active = client.get("/api/playback/active")
            assert active.status_code == 200
            assert active.json() == {"session": None}
    finally:
        reset_engine()


def test_play_endpoint_vlc_active_snapshot(tmp_path):
    app, settings = _make_app(tmp_path, player="vlc")
    episode_id, _derived = _seed_downloaded(tmp_path)
    recorder = SpawnRecorder()
    _install_service(
        app,
        settings,
        recorder,
        vlc_status_fetcher=sequence_fetcher([(100, 1000)]),
        which_fn=_which,
    )
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/play")
            assert r.status_code == 200, r.text
            assert r.json()["mode"] == "vlc"
            assert recorder.calls[0][0] == "/usr/bin/vlc"
            time.sleep(0.1)
            active = client.get("/api/playback/active")
            assert active.status_code == 200, active.text
            session = active.json()["session"]
            assert session["episode_id"] == episode_id
            assert session["player"] == "vlc"
            assert session["position_seconds"] == 100
            assert session["runtime_seconds"] == 1000
            assert session["started_at"]
    finally:
        reset_engine()


def test_play_endpoint_lan_mode_403(tmp_path, monkeypatch):
    app, settings = _make_app(tmp_path, player="vlc")
    episode_id, _derived = _seed_downloaded(tmp_path)
    recorder = SpawnRecorder()
    _install_service(app, settings, recorder, which_fn=_which)
    monkeypatch.setattr(settings, "lan", True)
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/play")
            assert r.status_code == 403, r.text
            assert r.json()["detail"] == (
                "Open is disabled in LAN mode — open the file from the host machine"
            )
            assert recorder.calls == []
    finally:
        reset_engine()


def test_play_endpoint_missing_file_and_episode_404(tmp_path):
    app, settings = _make_app(tmp_path, player="vlc")
    episode_id, _derived = _seed_downloaded(tmp_path, with_file=False)
    recorder = SpawnRecorder()
    _install_service(app, settings, recorder, which_fn=_which)
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/play")
            assert r.status_code == 404, r.text
            assert r.json()["detail"] == "Downloaded file not found on disk"
            assert recorder.calls == []
            missing = client.post("/api/episodes/9999/play")
            assert missing.status_code == 404
            assert missing.json()["detail"] == "Episode not found"
    finally:
        reset_engine()


# ------------------------------------------------------------- playlists


def test_mpv_playlist_argv_and_advancement_finalizes_previous(tmp_path):
    settings = _init(tmp_path, player="mpv")
    ep1 = _seed_episode(progress=0, runtime=1000, number=1)
    ep2 = _seed_episode(progress=0, runtime=1000, number=2)
    p1 = _media(tmp_path, "a.mkv")
    p2 = _media(tmp_path, "b.mkv")
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        mpv_fetcher=sequence_fetcher([(950, 1000, str(p1)), (100, 1000, str(p2))]),
    )

    async def main():
        result = await service.play_playlist([(ep1, p1), (ep2, p2)])
        assert result.mode == "mpv"
        assert result.episode_ids == [ep1, ep2]
        assert result.player_episodes_started == 2
        assert result.episode_id == ep1
        argv = recorder.calls[0]
        assert argv[0] == "/usr/bin/mpv"
        assert argv[-2:] == [str(p1), str(p2)]  # all files, in order
        await _wait_until(lambda: (service.active() or {}).get("episode_id") == ep2)
        active = service.active()
        assert active["episode_id"] == ep2
        assert active["playlist_episode_ids"] == [ep1, ep2]
        assert active["playlist_index"] == 1
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row1 = _episode_row(ep1)
    assert row1["watched_at"] is not None  # finalized at >=92% on advance
    assert row1["progress"] == 950
    row2 = _episode_row(ep2)
    assert row2["progress"] == 100  # >=30s kept, not watched
    assert row2["watched_at"] is None


def test_vlc_playlist_argv_and_basename_advancement(tmp_path):
    settings = _init(tmp_path, player="vlc")
    ep1 = _seed_episode(progress=0, runtime=1000, number=1)
    ep2 = _seed_episode(progress=0, runtime=1000, number=2)
    p1 = _media(tmp_path, "a.mkv")
    p2 = _media(tmp_path, "b.mkv")
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        # VLC status filename is a basename (live-verified).
        vlc_fetcher=sequence_fetcher([(940, 1000, "a.mkv"), (10, 1000, "b.mkv")]),
    )

    async def main():
        result = await service.play_playlist([(ep1, p1), (ep2, p2)])
        assert result.mode == "vlc"
        assert result.player_episodes_started == 2
        argv = recorder.calls[0]
        assert "--no-one-instance" in argv
        sep = argv.index("--")
        assert argv[sep + 1 :] == [str(p1), str(p2)]
        # Wait for the poll loop to advance (fixed sleeps flake under
        # full-suite load when the event loop is slow to schedule).
        for _ in range(200):
            if service.active()["playlist_index"] == 1:
                break
            await asyncio.sleep(0.01)
        assert service.active()["playlist_index"] == 1
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep1)["watched_at"] is not None
    assert _episode_row(ep1)["progress"] == 940
    # ep2 exited below the 30s resume floor: progress cleared.
    assert _episode_row(ep2)["progress"] == 0
    assert _episode_row(ep2)["watched_at"] is None


def test_playlist_fallback_opens_first_file_only(tmp_path, monkeypatch):
    started = _capture_startfile(monkeypatch)
    settings = _init(tmp_path, player="none")
    ep1 = _seed_episode(progress=0, runtime=1000, number=1)
    ep2 = _seed_episode(progress=0, runtime=1000, number=2)
    p1 = _media(tmp_path, "a.mkv")
    p2 = _media(tmp_path, "b.mkv")
    recorder = SpawnRecorder()
    service = _service(settings, recorder)

    async def main():
        result = await service.play_playlist([(ep1, p1), (ep2, p2)])
        assert result.mode == "fallback"
        assert result.episode_ids == [ep1, ep2]
        assert result.player_episodes_started == 1
        if sys.platform.startswith("win"):
            assert started == [str(p1)]
            assert recorder.calls == []
        else:
            assert recorder.calls == [["xdg-open", str(p1)]]
        assert service.active() is None
        await service.shutdown()

    asyncio.run(main())


def test_single_play_active_includes_playlist_fields(tmp_path):
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=0, runtime=1000)
    recorder = SpawnRecorder()
    service = _service(settings, recorder)

    async def main():
        await service.play(episode_id, _media(tmp_path))
        active = service.active()
        assert active["playlist_episode_ids"] == [episode_id]
        assert active["playlist_index"] == 0
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())


def test_vlc_status_parsers_against_live_xml_shapes():
    """Parser shapes captured live from VLC 3.0.24 status.xml /
    playlist.xml during a two-file playlist run (filename info and
    current-leaf URI both advance with the current item)."""
    import xml.etree.ElementTree as ET

    from app.playback import (
        _vlc_current_key_from_playlist,
        _vlc_current_key_from_status,
    )

    status = ET.fromstring(
        "<root><state>playing</state><time>2</time><length>4</length>"
        "<information><category name='meta'>"
        "<info name='filename'>beta_ep2.mp4</info>"
        "</category></information></root>"
    )
    assert _vlc_current_key_from_status(status) == "beta_ep2.mp4"

    playlist = ET.fromstring(
        '<node><node name="Playlist">'
        '<leaf name="alpha_ep1.mp4" uri="file:///tmp/opencode/vlcverify/alpha_ep1.mp4"/>'
        '<leaf name="beta_ep2.mp4" uri="file:///tmp/opencode/vlcverify/beta_ep2.mp4" current="current"/>'
        "</node></node>"
    )
    assert _vlc_current_key_from_playlist(playlist) == (
        "/tmp/opencode/vlcverify/beta_ep2.mp4"
    )


# ------------------------------------------------- attribution regressions
#
# Live bug: a playlist session on E02 (polled/persisted ~1724s) was killed
# externally; the shutdown-side poll carried another item's position
# (1138s) and it was persisted against E02, regressing progress. Polls are
# now persisted only when attributable to the session's current episode.


def _seed_ep2_ep3(tmp_path):
    ep2 = _seed_episode(progress=0, runtime=2823, number=2)
    ep3 = _seed_episode(progress=0, runtime=2702, number=3)
    p2 = _media(tmp_path, "s01e02.mkv")
    p3 = _media(tmp_path, "s01e03.mkv")
    return ep2, ep3, p2, p3


def test_playlist_wrong_episode_poll_never_regresses_previous_episode(tmp_path):
    """Regression: ep2 pos1700 (file=ep2), then a SINGLE pos1138 poll
    with filename=ep3 (wrong-episode/shutdown artifact), then ep2 again.
    ep2 stays 1700 (not 1138); ep3 is untouched by that poll. (A single
    implausible poll must not advance — see the sustained-change tests
    below for the two-consecutive-polls acceptance rule.)"""
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher(
            [(1700, 2823, str(p2)), (1138, 2702, str(p3)), (1700, 2823, str(p2))]
        ),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await _wait_until(lambda: _episode_row(ep2)["progress"] == 1700)
        assert _episode_row(ep2)["progress"] == 1700
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row2 = _episode_row(ep2)
    assert row2["progress"] == 1700
    assert row2["watched_at"] is None
    row3 = _episode_row(ep3)
    assert row3["progress"] == 0
    assert row3["watched_at"] is None


def test_exit_final_fetch_for_next_episode_is_discarded(tmp_path):
    """The process-exit final fetch must never advance or write: a
    different-item reading during shutdown is an artifact, even when the
    previous episode is essentially finished (a regular poll like this
    would legitimately advance)."""
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    state = {"exited": False}

    async def fetch(session=None):
        # Never suspends, so no regular poll can interleave between the
        # flag flip and proc.exit() below.
        if state["exited"]:
            return (500, 2702, str(p3))
        return (2700, 2823, str(p2))

    service = _service(settings, recorder, vlc_fetcher=fetch)

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        # Wait until the first poll is attributed before flipping the
        # flag: after that the poll loop is in its wait state, so the
        # flip + exit below (no await between) cannot be interleaved
        # by a regular poll reading the post-exit fetcher value.
        await _wait_until(
            lambda: (service.active() or {}).get("position_seconds") == 2700
        )
        state["exited"] = True
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row2 = _episode_row(ep2)
    assert row2["progress"] == 2700
    assert row2["watched_at"] is not None  # >=92% finalized on exit
    row3 = _episode_row(ep3)
    assert row3["progress"] == 0
    assert row3["watched_at"] is None


def test_playlist_sustained_implausible_advancement_accepted(tmp_path):
    """Deadlock regression: ep2 at 1700/2823 (<92%), then ep3 polls at
    pos900/905. ep3's DB progress is 0, so 900 > 0+60 is implausible vs
    ep3 and ep2 is not finished — the old plausibility gate discarded
    every ep3 poll forever and the session stuck on ep2. Two consecutive
    mapped ep3 polls must now advance: ep2 finalized NOT watched with
    progress 1700 preserved, ep3 tracked at 905."""
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher(
            [(1700, 2823, str(p2)), (900, 2702, str(p3)), (905, 2702, str(p3))]
        ),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await _wait_until(
            lambda: (
                (service.active() or {}).get("episode_id") == ep3
                and service.active()["position_seconds"] == 905
            )
        )
        active = service.active()
        assert active["episode_id"] == ep3
        assert active["playlist_index"] == 1
        assert active["position_seconds"] == 905
        assert _episode_row(ep3)["progress"] == 905
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    row2 = _episode_row(ep2)
    assert row2["watched_at"] is None  # 1700/2823 < 92%: finalized unwatched
    assert row2["progress"] == 1700  # prev progress preserved, not 900/905
    row3 = _episode_row(ep3)
    assert row3["progress"] == 905
    assert row3["watched_at"] is None


def test_playlist_single_implausible_poll_then_back_does_not_advance(tmp_path):
    """Guardrail: ONE implausible ep3 poll, then ep2 file again (twice,
    so a non-resetting counter would wrongly combine the two singles and
    advance on the second) must NOT advance. ep3 stays untouched."""
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher(
            [
                (1700, 2823, str(p2)),
                (900, 2702, str(p3)),  # single implausible poll
                (1700, 2823, str(p2)),  # back on ep2: resets the pending count
                (900, 2702, str(p3)),  # another single, must not combine
                (1705, 2823, str(p2)),
            ]
        ),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await _wait_until(lambda: _episode_row(ep2)["progress"] == 1705)
        active = service.active()
        assert active["episode_id"] == ep2
        assert active["playlist_index"] == 0
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep3)["progress"] == 0
    assert _episode_row(ep3)["watched_at"] is None
    row2 = _episode_row(ep2)
    assert row2["progress"] == 1705
    assert row2["watched_at"] is None


def test_on_episode_watched_callback_fires_only_on_watched_finalize(tmp_path):
    """MINOR keep-next wiring: the on_episode_watched callback fires
    exactly once when finalization transitions an episode to watched
    (>=92%), and does NOT fire on a non-watched finalize or when the
    episode was already watched."""
    from datetime import datetime, timezone

    settings = _init(tmp_path, player="vlc")
    watched_calls: list[int] = []

    async def run_one(fetcher, episode_id):
        recorder = SpawnRecorder()
        service = _service(
            settings,
            recorder,
            vlc_fetcher=fetcher,
            on_episode_watched=lambda ep_id: watched_calls.append(ep_id),
        )
        await service.play(episode_id, _media(tmp_path, f"cb-{episode_id}.mkv"))
        await asyncio.sleep(0.05)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    ep_watched = _seed_episode(progress=0, runtime=1000, number=11)
    ep_plain = _seed_episode(progress=0, runtime=1000, number=12)
    ep_already = _seed_episode(progress=0, runtime=1000, number=13)
    already_at = datetime(2026, 1, 1, tzinfo=timezone.utc)
    session = get_session_factory()()
    try:
        session.get(Episode, ep_already).watched_at = already_at
        session.commit()
    finally:
        session.close()

    async def main():
        # >=92% finalize: watched transition -> callback exactly once.
        await run_one(sequence_fetcher([(950, 1000)]), ep_watched)
        assert watched_calls == [ep_watched]
        # Mid-progress finalize: not watched -> no callback.
        await run_one(sequence_fetcher([(500, 1000)]), ep_plain)
        assert watched_calls == [ep_watched]
        # Already watched before finalize: no second callback, and the
        # original watched_at timestamp is preserved.
        await run_one(sequence_fetcher([(950, 1000)]), ep_already)
        assert watched_calls == [ep_watched]

    asyncio.run(main())
    assert _episode_row(ep_watched)["watched_at"] is not None
    assert _episode_row(ep_plain)["watched_at"] is None
    assert _episode_row(ep_plain)["progress"] == 500
    # SQLite drops tzinfo on read; compare naive UTC values.
    assert _episode_row(ep_already)["watched_at"].replace(
        tzinfo=None
    ) == already_at.replace(tzinfo=None)


def test_playlist_advancement_finalizes_finished_and_tracks_next(tmp_path):
    """ep2 pos2700/2823 (>=92%), then filename=ep3 pos10: ep2 watched_at
    set from its own last position; ep3 tracking starts at 10."""
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher([(2700, 2823, str(p2)), (10, 2702, str(p3))]),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await _wait_until(
            lambda: (
                (service.active() or {}).get("episode_id") == ep3
                and service.active()["position_seconds"] == 10
            )
        )
        active = service.active()
        assert active["episode_id"] == ep3
        assert active["playlist_index"] == 1
        assert active["position_seconds"] == 10
        assert _episode_row(ep2)["watched_at"] is not None
        assert _episode_row(ep2)["progress"] == 2700
        assert _episode_row(ep3)["progress"] == 10  # poll persisted pre-exit
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["watched_at"] is not None
    assert _episode_row(ep2)["progress"] == 2700
    # ep3 exited below the 30s resume floor: finalize clears its progress.
    assert _episode_row(ep3)["progress"] == 0
    assert _episode_row(ep3)["watched_at"] is None


def test_same_episode_seek_back_persists_lower_position(tmp_path):
    """Same-file seek-back is legitimate: pos1700 -> pos600 with the ep2
    filename sustained persists 600."""
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher([(1700, 2823, str(p2)), (600, 2823, str(p2))]),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await _wait_until(lambda: _episode_row(ep2)["progress"] == 600)
        assert _episode_row(ep2)["progress"] == 600
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["progress"] == 600
    assert _episode_row(ep2)["watched_at"] is None
    assert _episode_row(ep3)["progress"] == 0


def test_playlist_unmapped_key_poll_is_discarded(tmp_path):
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher(
            [(1700, 2823, str(p2)), (1138, 2702, "other_episode.mkv")]
        ),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await asyncio.sleep(0.05)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["progress"] == 1700
    assert _episode_row(ep3)["progress"] == 0


def test_playlist_keyless_decrease_is_discarded(tmp_path):
    """Keyless (mapping-by-order) polls in a playlist session attribute
    only while non-decreasing: a keyless drop cannot be distinguished
    from a foreign item's position."""
    settings = _init(tmp_path, player="vlc")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher([(1700, 2823), (1138, 2823)]),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await asyncio.sleep(0.05)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["progress"] == 1700
    assert _episode_row(ep3)["progress"] == 0


def test_playlist_keyless_polls_stop_at_current_length(tmp_path):
    """Mapping-by-order fallback: keyless polls attribute to the current
    episode only until its known length elapses."""
    settings = _init(tmp_path, player="vlc")
    ep2 = _seed_episode(progress=0, runtime=1000, number=2)
    ep3 = _seed_episode(progress=0, runtime=1000, number=3)
    p2 = _media(tmp_path, "s01e02.mkv")
    p3 = _media(tmp_path, "s01e03.mkv")
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        vlc_fetcher=sequence_fetcher([(900, 1000), (1200, 1000)]),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await _wait_until(lambda: _episode_row(ep2)["progress"] == 900)
        assert _episode_row(ep2)["progress"] == 900
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["progress"] == 900
    assert _episode_row(ep2)["watched_at"] is None  # 90% < 92%
    assert _episode_row(ep3)["progress"] == 0


def test_mpv_playlist_wrong_path_poll_never_regresses_previous_episode(tmp_path):
    """mpv twin of the VLC wrong-episode test: a single implausible ep3
    poll between ep2 polls is discarded and never regresses ep2."""
    settings = _init(tmp_path, player="mpv")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        mpv_fetcher=sequence_fetcher(
            [(1700, 2823, str(p2)), (1138, 2702, str(p3)), (1700, 2823, str(p2))]
        ),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await asyncio.sleep(0.05)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["progress"] == 1700
    assert _episode_row(ep2)["watched_at"] is None
    assert _episode_row(ep3)["progress"] == 0


def test_mpv_playlist_advancement_by_playlist_index(tmp_path):
    """mpv equivalent (index key): ep2 finished >=92%, then playlist-pos=1
    at pos100 -> ep2 watched, ep3 tracked from its own poll."""
    settings = _init(tmp_path, player="mpv")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        mpv_fetcher=sequence_fetcher([(2700, 2823, str(p2)), (100, 2702, 1)]),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await _wait_until(lambda: _episode_row(ep3)["progress"] == 100)
        active = service.active()
        assert active["episode_id"] == ep3
        assert active["playlist_index"] == 1
        assert _episode_row(ep3)["progress"] == 100
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["watched_at"] is not None
    assert _episode_row(ep2)["progress"] == 2700
    assert _episode_row(ep3)["progress"] == 100
    assert _episode_row(ep3)["watched_at"] is None


def test_mpv_same_path_seek_back_persists_lower_position(tmp_path):
    settings = _init(tmp_path, player="mpv")
    ep2, ep3, p2, p3 = _seed_ep2_ep3(tmp_path)
    recorder = SpawnRecorder()
    service = _service(
        settings,
        recorder,
        mpv_fetcher=sequence_fetcher([(1700, 2823, str(p2)), (600, 2823, str(p2))]),
    )

    async def main():
        await service.play_playlist([(ep2, p2), (ep3, p3)])
        await asyncio.sleep(0.05)
        recorder.procs[0].exit()
        await _wait_stopped(service)
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(ep2)["progress"] == 600
    assert _episode_row(ep3)["progress"] == 0


def test_process_exit_finalizes_promptly_within_one_poll_cycle(tmp_path):
    """Exit during a long poll interval must finalize promptly (raced
    against proc.wait), not after a full interval sleep."""
    settings = _init(tmp_path, player="vlc")
    episode_id = _seed_episode(progress=0, runtime=1000)
    recorder = SpawnRecorder()
    service = PlaybackService(
        settings,
        session_factory=lambda: get_session_factory(settings)(),
        spawn_fn=recorder,
        vlc_status_fetcher=sequence_fetcher([(500, 1000)]),
        mpv_position_fetcher=sequence_fetcher([(500, 1000)]),
        which_fn=_which,
        mime_query_fn=lambda mimetype: "",
        poll_interval=30.0,
        terminate_timeout=1.0,
    )

    async def main():
        await service.play(episode_id, _media(tmp_path))

        async def exit_soon():
            await asyncio.sleep(0.1)
            recorder.procs[0].exit()

        asyncio.create_task(exit_soon())
        started = time.monotonic()
        task = service.active_session.poll_task
        await asyncio.wait_for(task, timeout=3)
        assert time.monotonic() - started < 3
        assert service.active() is None
        await service.shutdown()

    asyncio.run(main())
    assert _episode_row(episode_id)["progress"] == 500


@pytest.mark.parametrize("fetcher_kind", ["raises", "hangs"])
def test_dead_spawn_clears_session_promptly_and_keeps_saved_progress(
    tmp_path, fetcher_kind
):
    """Live regression: mpv died at spawn (fatal argv), so no IPC socket
    ever appeared and no poll ever succeeded, yet the session stayed
    registered "active" (position null) indefinitely. A proc that is
    already exited (returncode set) with a fetcher that raises or
    never returns must clear the session within ~one poll cycle and
    finalize from the saved DB position (1724) -- never regress it."""
    settings = _init(tmp_path, player="mpv")
    episode_id = _seed_episode(progress=1724, runtime=2823)
    recorder = SpawnRecorder()

    async def dead_spawn(argv):
        recorder.calls.append(list(argv))
        proc = FakeProc()
        proc.exit(1)
        recorder.procs.append(proc)
        return proc

    if fetcher_kind == "raises":

        async def fetcher(session=None):
            raise RuntimeError("mpv IPC socket never appeared")

    else:

        async def fetcher(session=None):
            await asyncio.Event().wait()  # never returns

    service = _service(settings, dead_spawn, mpv_fetcher=fetcher)

    async def main():
        result = await service.play(episode_id, _media(tmp_path))
        assert result.mode == "mpv"
        assert result.resumed_from == 1724
        assert recorder.procs[0].returncode == 1
        started = time.monotonic()
        await _wait_stopped(service)  # wait_for(..., timeout=3) inside
        assert time.monotonic() - started < 3
        assert service.active() is None
        assert service.active_session is None
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 1724  # unchanged saved progress
    assert row["runtime"] == 2823
    assert row["watched_at"] is None
