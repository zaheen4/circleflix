"""Layered player discovery, MPC web parsing/driver, mpv named-pipe
framing, and the Windows fallback launch — all with fakes (offline)."""

import asyncio
import io
import json
import os
import sys
import types

import httpx
import pytest

import app.playback as playback_module
from app.config import Settings
from app.db import get_session_factory, init_db, reset_engine
from app.playback import (
    PlaybackService,
    _classify_player_hint,
    _default_mpc_status_fetcher,
    _default_mpv_position_fetcher,
    _mpv_pipe_position_fetcher,
    _parse_mpc_status_json,
    _parse_mpc_variables_html,
    _parse_open_command,
    detect_player,
    detect_player_detailed,
)
from test_playback import (
    SpawnRecorder,
    _episode_row,
    _init,
    _media,
    _seed_episode,
    sequence_fetcher,
)


def _which_map(mapping):
    return lambda name: mapping.get(name)


def _exe(tmp_path, *parts):
    path = tmp_path.joinpath(*parts)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(b"fake-exe")
    return path


# ------------------------------------------------------------------ classification


@pytest.mark.parametrize(
    ("hint", "expected"),
    [
        ("VideoLAN.VLC", "vlc"),
        (r"C:\Program Files\VideoLAN\VLC\vlc.exe", "vlc"),
        ("org.videolan.VLC.desktop", "vlc"),
        ("mpv", "mpv"),
        ("org.mpv.MPV.desktop", "mpv"),
        (r"C:\mpv\mpv.exe", "mpv"),
        ("MPC-HC", "mpc"),
        (r"C:\Program Files\MPC-HC\mpc-hc64.exe", "mpc"),
        ("MPC-BE", "mpc"),
        ("MediaPlayerClassic", "mpc"),
        ("PotPlayer", "potplayer"),
        (r"C:\Games\PotPlayer\PotPlayerMini64.exe", "potplayer"),
        ("SMPlayer", "smplayer"),
        ("Windows Media Player", "wmplayer"),
        ("totem.desktop", None),
        ("", None),
        (None, None),
    ],
)
def test_classify_player_hint_table(hint, expected):
    assert _classify_player_hint(hint) == expected


@pytest.mark.parametrize(
    ("command", "env", "expected"),
    [
        (
            r'"C:\Program Files\VideoLAN\VLC\vlc.exe" --started-from-file "%1"',
            {},
            r"C:\Program Files\VideoLAN\VLC\vlc.exe",
        ),
        (r"C:\mpv\mpv.exe %1", {}, r"C:\mpv\mpv.exe"),
        (
            r'"%ProgramFiles%\VideoLAN\VLC\vlc.exe" "%1"',
            {"ProgramFiles": r"C:\PF"},
            r"C:\PF\VideoLAN\VLC\vlc.exe",
        ),
        ("", {}, None),
        (None, {}, None),
    ],
)
def test_parse_open_command_cases(command, env, expected):
    assert _parse_open_command(command, env) == expected


# ------------------------------------------------------------------ precedence


def test_explicit_player_path_wins_in_auto(tmp_path):
    exe = _exe(tmp_path, "vlc")
    detected = detect_player_detailed(
        "auto",
        player_path=str(exe),
        which_fn=_which_map({"mpv": "/usr/bin/mpv"}),
        mime_query_fn=lambda mt: "org.mpv.MPV.desktop",
        platform_name="linux",
    )
    assert detected.mode == "vlc"
    assert detected.binary == str(exe)
    assert detected.source == "player_path"
    assert detected.tracked is True


def test_explicit_player_path_named_mode_protocol_from_mode(tmp_path):
    exe = _exe(tmp_path, "custom-player")
    detected = detect_player_detailed(
        "mpv",
        player_path=str(exe),
        which_fn=_which_map({"mpv": "/usr/bin/mpv"}),
        platform_name="linux",
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "mpv",
        str(exe),
        "player_path",
    )


def test_invalid_player_path_falls_through(tmp_path):
    detected = detect_player_detailed(
        "vlc",
        player_path=str(tmp_path / "missing" / "vlc"),
        which_fn=_which_map({"vlc": "/usr/bin/vlc"}),
        platform_name="linux",
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "vlc",
        "/usr/bin/vlc",
        "path",
    )


def test_player_path_bare_name_resolved_via_which():
    detected = detect_player_detailed(
        "auto",
        player_path="mpv",
        which_fn=_which_map({"mpv": "/opt/mpv/bin/mpv"}),
        mime_query_fn=lambda mt: "",
        platform_name="linux",
        exists_fn=lambda p: False,
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "mpv",
        "/opt/mpv/bin/mpv",
        "player_path",
    )


def test_registry_tracked_wins_over_path(tmp_path):
    exe = _exe(tmp_path, "mpc-hc64.exe")
    detected = detect_player_detailed(
        "auto",
        which_fn=_which_map({"vlc": "/usr/bin/vlc"}),
        registry_reader=lambda env: ("mpc", str(exe), "MPC-HC"),
        platform_name="win32",
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "mpc",
        str(exe),
        "association",
    )
    assert detected.default_player == "mpc"
    assert detected.tracked is True


def test_registry_untracked_default_short_circuits_path(tmp_path):
    exe = _exe(tmp_path, "PotPlayerMini64.exe")
    detected = detect_player_detailed(
        "auto",
        which_fn=_which_map({"vlc": "/usr/bin/vlc"}),
        registry_reader=lambda env: ("potplayer", str(exe), "PotPlayer"),
        platform_name="win32",
    )
    assert detected.mode is None
    assert detected.binary == str(exe)
    assert detected.default_player == "potplayer"
    assert detected.tracked is False
    assert detect_player(
        "auto",
        which_fn=_which_map({"vlc": "/usr/bin/vlc"}),
        registry_reader=lambda env: ("potplayer", str(exe), "PotPlayer"),
        platform_name="win32",
    ) == (None, None)


def test_path_fallback_order_vlc_then_mpv_then_mpc():
    detected = detect_player_detailed(
        "auto",
        which_fn=_which_map({"mpc-be64": "/usr/bin/mpc-be64", "mpv": "/usr/bin/mpv"}),
        mime_query_fn=lambda mt: "",
        platform_name="linux",
    )
    assert (detected.mode, detected.source) == ("mpv", "path")

    detected = detect_player_detailed(
        "auto",
        which_fn=_which_map({"mpc-be64": "/usr/bin/mpc-be64"}),
        mime_query_fn=lambda mt: "",
        platform_name="linux",
    )
    assert (detected.mode, detected.binary) == ("mpc", "/usr/bin/mpc-be64")


def test_linux_association_binary_missing_falls_through_to_path():
    detected = detect_player_detailed(
        "auto",
        which_fn=_which_map({"mpv": "/usr/bin/mpv"}),
        mime_query_fn=lambda mt: "vlc.desktop",
        platform_name="linux",
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "mpv",
        "/usr/bin/mpv",
        "path",
    )


def test_windows_probes_program_files(tmp_path):
    pf = tmp_path / "PF"
    exe = _exe(pf, "VideoLAN", "VLC", "vlc.exe")
    detected = detect_player_detailed(
        "auto",
        which_fn=lambda name: None,
        registry_reader=lambda env: (None, None, None),
        platform_name="win32",
        env={"ProgramFiles": str(pf)},
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "vlc",
        str(exe),
        "probe",
    )


def test_windows_probes_winget_glob_and_scoop(tmp_path):
    local = tmp_path / "Local"
    exe = _exe(
        local, "Microsoft", "WinGet", "Packages", "VideoLAN.VLC_1.2", "vlc.exe"
    )
    detected = detect_player_detailed(
        "auto",
        which_fn=lambda name: None,
        registry_reader=lambda env: (None, None, None),
        platform_name="win32",
        env={"LOCALAPPDATA": str(local)},
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "vlc",
        str(exe),
        "probe",
    )

    profile = tmp_path / "profile"
    scoop_exe = _exe(profile, "scoop", "apps", "mpv", "current", "mpv.exe")
    detected = detect_player_detailed(
        "auto",
        which_fn=lambda name: None,
        registry_reader=lambda env: (None, None, None),
        platform_name="win32",
        env={"USERPROFILE": str(profile)},
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "mpv",
        str(scoop_exe),
        "probe",
    )


def test_probe_existence_gating_miss_returns_none(tmp_path):
    detected = detect_player_detailed(
        "auto",
        which_fn=lambda name: None,
        registry_reader=lambda env: (None, None, None),
        platform_name="win32",
        env={"ProgramFiles": str(tmp_path / "empty-pf")},
    )
    assert (detected.mode, detected.binary, detected.tracked) == (None, None, False)


def test_bundled_mp_v_candidate_when_frozen_dir_given(tmp_path):
    exe_dir = tmp_path / "bundle"
    exe = _exe(exe_dir, "mpv", "mpv.exe")
    detected = detect_player_detailed(
        "mpv",
        which_fn=lambda name: None,
        platform_name="win32",
        frozen_exe_dir=exe_dir,
    )
    assert (detected.mode, detected.binary, detected.source) == (
        "mpv",
        str(exe),
        "bundled",
    )


def test_detection_never_raises_on_broken_seams():
    def boom(*args, **kwargs):
        raise RuntimeError("boom")

    detected = detect_player_detailed(
        "auto",
        which_fn=_which_map({"vlc": "/usr/bin/vlc"}),
        mime_query_fn=boom,
        platform_name="linux",
    )
    assert detected.mode == "vlc"  # PATH stage still reached


def test_mpc_preference_via_path_candidates():
    assert detect_player(
        "mpc",
        which_fn=_which_map({"mpc-hc": "/opt/mpc-hc.exe"}),
        platform_name="win32",
    ) == ("mpc", "/opt/mpc-hc.exe")
    settings = Settings(_env_file=None, player="MPC")
    assert settings.player == "mpc"


# ------------------------------------------------------------------ MPC parsing


def test_parse_mpc_variables_html_elements():
    html = (
        '<span id="state">2</span>'
        '<span id="currentimage"></span>'
        '<span id="position">125000</span>'
        '<span id="duration">2500000</span>'
        '<span id="filename">ep01.mkv</span>'
        '<span id="filedir">C:\\Media\\Show</span>'
    )
    position, duration, key, state = _parse_mpc_variables_html(html)
    assert position == 125.0
    assert duration == 2500.0
    assert key == r"C:\Media\Show\ep01.mkv"
    assert state == 2


def test_parse_mpc_variables_html_positionstrings_and_assignments():
    html = (
        '<span id="positionstring">0:02:05</span>'
        '<span id="durationstring">1:00:00</span>'
        '<span id="filename">ep02.mkv</span>'
        'var state = 1;'
    )
    position, duration, key, state = _parse_mpc_variables_html(html)
    assert (position, duration, key, state) == (125.0, 3600.0, "ep02.mkv", 1)


def test_parse_mpc_variables_html_stopped_has_no_position():
    html = '<span id="state">0</span><span id="position">5000</span>'
    position, _duration, _key, state = _parse_mpc_variables_html(html)
    assert position is None
    assert state == 0


def test_parse_mpc_status_json_aliases():
    payload = {
        "state": "playing",
        "position": 125,
        "duration": 2500,
        "filename": "ep01.mkv",
        "filedir": "/media/show",
    }
    assert _parse_mpc_status_json(payload) == (
        125.0,
        2500.0,
        "/media/show/ep01.mkv",
        2,
    )


def _install_fake_mpc_http(monkeypatch, *, variables_status=200, variables_body="", status_body=None):
    def handler(request):
        if request.url.path.endswith("variables.html"):
            return httpx.Response(variables_status, text=variables_body)
        return httpx.Response(200, json=status_body or {})

    real_client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
    monkeypatch.setattr(
        httpx, "AsyncClient", lambda *a, **k: real_client
    )
    return real_client


def test_mpc_fetcher_variables_html(monkeypatch):
    _install_fake_mpc_http(
        monkeypatch,
        variables_body=(
            '<span id="state">2</span>'
            '<span id="positionstring">0:02:05</span>'
            '<span id="durationstring">0:41:40</span>'
            '<span id="filename">ep01.mkv</span>'
        ),
    )
    session = types.SimpleNamespace(socket_path=None)
    result = asyncio.run(_default_mpc_status_fetcher(session))
    assert result == (125.0, 2500.0, "ep01.mkv")


def test_mpc_fetcher_falls_back_to_status_json(monkeypatch):
    _install_fake_mpc_http(
        monkeypatch,
        variables_status=404,
        status_body={
            "state": 2,
            "position": 61,
            "duration": 2400,
            "filename": "ep03.mkv",
        },
    )
    session = types.SimpleNamespace(socket_path=None)
    result = asyncio.run(_default_mpc_status_fetcher(session))
    assert result == (61.0, 2400.0, "ep03.mkv")


# ------------------------------------------------------------------ MPC session flow


def _mpc_service(settings, recorder, fetcher):
    return PlaybackService(
        settings,
        session_factory=lambda: get_session_factory(settings)(),
        spawn_fn=recorder,
        mpc_status_fetcher=fetcher,
        which_fn=_which_map({"mpc-hc64": "/usr/bin/mpc-hc64"}),
        poll_interval=0.01,
        terminate_timeout=1.0,
    )


def test_mpc_play_no_seek_argv_and_finalizes_watched(tmp_path):
    settings = _init(tmp_path, player="mpc")
    episode_id = _seed_episode(progress=500, runtime=1000)
    path = _media(tmp_path)
    recorder = SpawnRecorder()
    service = _mpc_service(
        settings,
        recorder,
        sequence_fetcher([(500, 1000, str(path)), (950, 1000, str(path))]),
    )

    async def main():
        result = await service.play(episode_id, path)
        assert result.mode == "mpc"
        assert result.resumed_from == 0  # no seek-on-launch for MPC
        assert recorder.calls == [["/usr/bin/mpc-hc64", str(path)]]
        recorder.procs[0].exit(0)
        await service.active_session.poll_task
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["watched_at"] is not None
    assert row["progress"] == 950
    reset_engine()


def test_mpc_unreachable_webui_finalizes_from_saved_progress(tmp_path, caplog):
    settings = _init(tmp_path, player="mpc")
    episode_id = _seed_episode(progress=500, runtime=1000)
    path = _media(tmp_path)
    recorder = SpawnRecorder()

    async def failing_fetcher(session=None):
        raise ConnectionError("connection refused")

    service = _mpc_service(settings, recorder, failing_fetcher)

    async def main():
        result = await service.play(episode_id, path)
        assert result.mode == "mpc"
        recorder.procs[0].exit(0)
        await service.active_session.poll_task
        await service.shutdown()

    asyncio.run(main())
    row = _episode_row(episode_id)
    assert row["progress"] == 500  # saved progress preserved, not overwritten
    assert row["watched_at"] is None
    assert "Web Interface" in caplog.text
    reset_engine()


# ------------------------------------------------------------------ mpv pipe


class _FakePipeSocket:
    def __init__(self, replies: bytes):
        self._reader = io.BytesIO(replies)
        self.sent = b""
        self.timeout = None
        self.closed = False

    def settimeout(self, timeout):
        self.timeout = timeout

    def sendall(self, data):
        self.sent += data

    def makefile(self, mode="rb"):
        return self._reader

    def close(self):
        self.closed = True


def _mpv_replies_bytes():
    lines = [
        {"request_id": 1, "data": 42.5},
        {"request_id": 2, "data": 100.0},
        {"request_id": 3, "data": 0},
        {"request_id": 4, "data": r"C:\media\ep.mkv"},
    ]
    return b"".join(json.dumps(line).encode() + b"\n" for line in lines)


def test_mpv_pipe_framing_via_fake_transport():
    fake = _FakePipeSocket(_mpv_replies_bytes())
    seen_paths = []

    def connect_fn(path):
        seen_paths.append(path)
        return fake

    session = types.SimpleNamespace(socket_path=r"\\.\pipe\circleflix-mpv-test99")
    result = asyncio.run(_mpv_pipe_position_fetcher(session, connect_fn=connect_fn))

    assert seen_paths == [r"\\.\pipe\circleflix-mpv-test99"]
    assert result == (42.5, 100.0, r"C:\media\ep.mkv")
    sent = [json.loads(line) for line in fake.sent.decode().splitlines() if line]
    assert [req["request_id"] for req in sent] == [1, 2, 3, 4]
    assert [req["command"] for req in sent] == [
        ["get_property", "time-pos"],
        ["get_property", "duration"],
        ["get_property", "playlist-pos"],
        ["get_property", "path"],
    ]
    assert fake.closed is True


def test_default_mpv_fetcher_dispatches_pipe_paths(monkeypatch):
    fake = _FakePipeSocket(_mpv_replies_bytes())
    monkeypatch.setattr(
        playback_module, "_named_pipe_connect", lambda path: fake
    )
    session = types.SimpleNamespace(socket_path=r"\\.\pipe\circleflix-mpv-x")
    result = asyncio.run(_default_mpv_position_fetcher(session))
    assert result == (42.5, 100.0, r"C:\media\ep.mkv")


# ------------------------------------------------------------------ fallback launch


def test_windows_fallback_uses_startfile(tmp_path, monkeypatch):
    settings = _init(tmp_path, player="none")
    episode_id = _seed_episode(progress=0, runtime=1000)
    path = _media(tmp_path)
    recorder = SpawnRecorder()
    service = PlaybackService(
        settings,
        session_factory=lambda: get_session_factory(settings)(),
        spawn_fn=recorder,
        poll_interval=0.01,
        terminate_timeout=1.0,
    )
    started = []
    monkeypatch.setattr(sys, "platform", "win32")
    monkeypatch.setattr(os, "startfile", lambda p: started.append(p), raising=False)

    async def main():
        result = await service.play(episode_id, path)
        assert result.mode == "fallback"
        await service.shutdown()

    asyncio.run(main())
    assert started == [str(path)]
    assert recorder.calls == []
    reset_engine()
