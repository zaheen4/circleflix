"""Built-in player streaming spike: real ffmpeg on tiny lavfi clips."""

import asyncio
import json
import shutil
import subprocess
import time
from pathlib import Path

import httpx
import pytest
from fastapi.testclient import TestClient

from app.api import streaming as streaming_module
from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app
from app.models import DownloadJob, DownloadJobStatus, Episode, Title, TitleKind

pytestmark = pytest.mark.skipif(
    shutil.which("ffmpeg") is None or shutil.which("ffprobe") is None,
    reason="ffmpeg/ffprobe not available",
)


def _ffmpeg(args):
    subprocess.run(
        ["ffmpeg", "-y", "-hide_banner", "-loglevel", "error", *args],
        check=True,
        capture_output=True,
        timeout=60,
    )


@pytest.fixture(scope="module")
def clips(tmp_path_factory):
    """(remux mkv, native mp4, subtitle mkv) 2s lavfi clips, built once."""
    root = tmp_path_factory.mktemp("clips")
    lavfi_v = "testsrc2=size=320x180:rate=10:duration=2"
    lavfi_a = "sine=frequency=440:sample_rate=48000:duration=2"
    mkv = root / "a_h264_aac.mkv"
    _ffmpeg(
        [
            "-f",
            "lavfi",
            "-i",
            lavfi_v,
            "-f",
            "lavfi",
            "-i",
            lavfi_a,
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-pix_fmt",
            "yuv420p",
            "-c:a",
            "aac",
            "-b:a",
            "64k",
            "-shortest",
            str(mkv),
        ]
    )
    mp4 = root / "d_control.mp4"
    _ffmpeg(
        [
            "-f",
            "lavfi",
            "-i",
            lavfi_v,
            "-f",
            "lavfi",
            "-i",
            lavfi_a,
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-pix_fmt",
            "yuv420p",
            "-c:a",
            "aac",
            "-b:a",
            "64k",
            "-shortest",
            str(mp4),
        ]
    )
    srt = root / "subs.srt"
    srt.write_text(
        "1\n00:00:00,000 --> 00:00:01,000\nHello spike subtitles\n\n"
        "2\n00:00:01,000 --> 00:00:02,000\nSecond line\n",
        encoding="utf-8",
    )
    sub_mkv = root / "e_h264_aac_subs.mkv"
    _ffmpeg(
        [
            "-i",
            str(mkv),
            "-i",
            str(srt),
            "-map",
            "0:v:0",
            "-map",
            "0:a:0",
            "-map",
            "1:0",
            "-c:v",
            "copy",
            "-c:a",
            "copy",
            "-c:s",
            "srt",
            "-metadata:s:s:0",
            "language=eng",
            "-metadata:s:s:0",
            "title=English spike",
            str(sub_mkv),
        ]
    )
    return {"mkv": mkv, "mp4": mp4, "sub_mkv": sub_mkv}


def _make_app(tmp_path):
    settings = Settings(
        db_path=tmp_path / "stream.db",
        library_path=tmp_path / "library",
        state_dir=tmp_path / "state",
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
    return app


def _seed_episode(clip_path, *, filename="s01e01.mkv"):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name="Spike Show", year=2026)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=1,
            name="eps1",
            filename=filename,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        session.refresh(title)
        session.add(
            DownloadJob(
                episode_id=episode.id,
                title_id=title.id,
                url="http://ftp6.example/s01e01.mkv",
                dest_path=str(clip_path),
                status=DownloadJobStatus.COMPLETE,
            )
        )
        session.commit()
        return episode.id
    finally:
        session.close()


def _wait_reaped(proc, timeout=3.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if proc is not None and proc.returncode is not None:
            return True
        time.sleep(0.02)
    return proc is not None and proc.returncode is not None


def test_tracks_shape_for_remux_clip(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/tracks")
            assert r.status_code == 200, r.text
            body = r.json()
            assert body["video_codec"] == "h264"
            assert body["container"] == "mkv"
            assert len(body["audio"]) == 1
            audio = body["audio"][0]
            assert audio["index"] == 1
            assert audio["codec"] == "aac"
            assert set(audio) == {"index", "codec", "language", "title", "default"}
            assert body["subtitles"] == []
    finally:
        reset_engine()


def test_tracks_lists_subtitle_stream(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["sub_mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/tracks")
            assert r.status_code == 200, r.text
            body = r.json()
            assert len(body["subtitles"]) == 1
            sub = body["subtitles"][0]
            assert sub["index"] == 2
            assert sub["codec"] == "subrip"
            assert sub["language"] == "eng"
            assert sub["title"] == "English spike"
    finally:
        reset_engine()


def test_stream_remux_returns_fmp4_and_reaps_child(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    manager = app.state.stream_sessions
    try:
        with TestClient(app) as client:
            with client.stream("GET", f"/api/playback/{episode_id}/stream") as r:
                assert r.status_code == 200, r.read()
                assert r.headers["content-type"].startswith("video/mp4")
                proc = manager.get(episode_id)
                body = r.read()
            assert body[4:8] == b"ftyp"
            assert proc is not None
            assert _wait_reaped(proc)
            assert manager.get(episode_id) is None
    finally:
        reset_engine()


def test_stream_with_start_seek_returns_fmp4(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream?start=1")
            assert r.status_code == 200, r.text
            assert r.content[4:8] == b"ftyp"
    finally:
        reset_engine()


def test_stream_invalid_audio_index_422(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream?audio=99")
            assert r.status_code == 422, r.text
            assert "Audio track 99 not found" in r.json()["detail"]
    finally:
        reset_engine()


def test_direct_mp4_range_206_and_ignores_start_audio(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mp4"], filename="s01e01.mp4")
    try:
        with TestClient(app) as client:
            r = client.get(
                f"/api/playback/{episode_id}/stream?start=15&audio=99",
                headers={"Range": "bytes=0-99"},
            )
            assert r.status_code == 206, r.text
            assert r.headers.get("content-range", "").startswith("bytes 0-99/")
            assert len(r.content) == 100
            full = client.get(f"/api/playback/{episode_id}/stream")
            assert full.status_code == 200
            assert full.content[: len(r.content)] == r.content
    finally:
        reset_engine()


def test_missing_binaries_503(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    monkeypatch.setattr(shutil, "which", lambda name: None)
    try:
        with TestClient(app) as client:
            tracks = client.get(f"/api/playback/{episode_id}/tracks")
            assert tracks.status_code == 503, tracks.text
            stream = client.get(f"/api/playback/{episode_id}/stream")
            assert stream.status_code == 503, stream.text
    finally:
        reset_engine()


def test_missing_ffmpeg_only_503_on_remux(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    real_which = shutil.which

    def fake_which(name, *args, **kwargs):
        if name == "ffmpeg":
            return None
        return real_which(name, *args, **kwargs)

    monkeypatch.setattr(shutil, "which", fake_which)
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream")
            assert r.status_code == 503, r.text
            assert "ffmpeg" in r.json()["detail"]
    finally:
        reset_engine()


def test_subtitles_vtt_extraction(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["sub_mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/subtitles/2.vtt")
            assert r.status_code == 200, r.text
            assert r.headers["content-type"].startswith("text/vtt")
            assert r.content.lstrip().startswith(b"WEBVTT")
            assert b"Hello spike subtitles" in r.content
    finally:
        reset_engine()


def test_subtitles_unknown_track_422(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["sub_mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/subtitles/1.vtt")
            assert r.status_code == 422, r.text
            assert r.json()["detail"] == "Subtitle track not found"
    finally:
        reset_engine()


def test_unknown_episode_and_missing_file_404(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(tmp_path / "does-not-exist.mkv")
    try:
        with TestClient(app) as client:
            missing_ep = client.get("/api/playback/9999/tracks")
            assert missing_ep.status_code == 404
            assert missing_ep.json()["detail"] == "Episode not found"
            missing_file = client.get(f"/api/playback/{episode_id}/tracks")
            assert missing_file.status_code == 404
            assert missing_file.json()["detail"] == (
                "Downloaded file not found on disk"
            )
            stream = client.get(f"/api/playback/{episode_id}/stream")
            assert stream.status_code == 404
    finally:
        reset_engine()


# ------------------------------------------------------- file-mode (stream.mp4)


def _counting_remux(monkeypatch):
    calls = []
    original = streaming_module._exec_remux

    async def spy(cmd, manager=None, episode_id=None):
        calls.append(list(cmd))
        return await original(cmd, manager, episode_id)

    monkeypatch.setattr(streaming_module, "_exec_remux", spy)
    return calls


def _cache_files(tmp_path):
    cache_dir = tmp_path / "state" / "stream-cache"
    if not cache_dir.is_dir():
        return []
    return sorted(p for p in cache_dir.iterdir() if p.is_file())


def _codecs_of(path):
    out = subprocess.run(
        [
            "ffprobe",
            "-v",
            "error",
            "-show_entries",
            "stream=codec_name,codec_type",
            "-of",
            "json",
            str(path),
        ],
        check=True,
        capture_output=True,
        text=True,
        timeout=30,
    )
    return sorted(
        (s["codec_type"], s["codec_name"]) for s in json.loads(out.stdout)["streams"]
    )


def test_file_mode_remux_complete_then_cache_hit(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    calls = _counting_remux(monkeypatch)
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert r.status_code == 200, r.text
            assert r.headers["content-type"].startswith("video/mp4")
            assert r.content[4:8] == b"ftyp"
            assert len(calls) == 1
            assert "+faststart" in calls[0]
            files = _cache_files(tmp_path)
            assert len(files) == 1
            cache_file = files[0]
            assert cache_file.suffix == ".mp4"
            assert cache_file.read_bytes() == r.content
            assert _codecs_of(cache_file) == [
                ("audio", "aac"),
                ("video", "h264"),
            ]
            mtime_ns = cache_file.stat().st_mtime_ns
            again = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert again.status_code == 200
            assert again.content == r.content
            assert len(calls) == 1  # cache hit: ffmpeg not re-run
            assert cache_file.stat().st_mtime_ns == mtime_ns
    finally:
        reset_engine()


def test_file_mode_range_206_slice(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            full = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert full.status_code == 200, full.text
            r = client.get(
                f"/api/playback/{episode_id}/stream.mp4",
                headers={"Range": "bytes=10-109"},
            )
            assert r.status_code == 206, r.text
            assert r.headers.get("content-range", "").startswith(
                f"bytes 10-109/{len(full.content)}"
            )
            assert r.content == full.content[10:110]
    finally:
        reset_engine()


def test_file_mode_native_mp4_served_direct_no_cache(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mp4"], filename="s01e01.mp4")
    calls = _counting_remux(monkeypatch)
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream.mp4?audio=99")
            assert r.status_code == 200, r.text
            assert r.content == clips["mp4"].read_bytes()
            assert calls == []
            assert _cache_files(tmp_path) == []
    finally:
        reset_engine()


def test_file_mode_concurrent_requests_single_remux(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    calls = _counting_remux(monkeypatch)
    try:

        async def main():
            transport = httpx.ASGITransport(app=app)
            async with httpx.AsyncClient(
                transport=transport, base_url="http://testserver"
            ) as client:
                url = f"/api/playback/{episode_id}/stream.mp4"
                return await asyncio.gather(client.get(url), client.get(url))

        responses = asyncio.run(main())
        assert [r.status_code for r in responses] == [200, 200]
        assert responses[0].content == responses[1].content
        assert responses[0].content[4:8] == b"ftyp"
        assert len(calls) == 1
        assert len(_cache_files(tmp_path)) == 1
    finally:
        reset_engine()


def test_file_mode_failure_cleans_partial(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])

    async def failing(cmd, manager=None, episode_id=None):
        Path(cmd[-1]).parent.mkdir(parents=True, exist_ok=True)
        Path(cmd[-1]).write_bytes(b"partial-garbage")
        return 1

    monkeypatch.setattr(streaming_module, "_exec_remux", failing)
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert r.status_code == 503, r.text
            assert r.json()["detail"] == "Could not remux media file"
            assert _cache_files(tmp_path) == []
    finally:
        reset_engine()


def test_file_mode_errors(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            assert client.get("/api/playback/9999/stream.mp4").status_code == 404
            bad_audio = client.get(f"/api/playback/{episode_id}/stream.mp4?audio=99")
            assert bad_audio.status_code == 422, bad_audio.text
        real_which = shutil.which

        def fake_which(name, *args, **kwargs):
            return None if name == "ffmpeg" else real_which(name, *args, **kwargs)

        monkeypatch.setattr(shutil, "which", fake_which)
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert r.status_code == 503, r.text
            assert "ffmpeg" in r.json()["detail"]
    finally:
        reset_engine()


def test_evict_other_episode_remuxes_keeps_current(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    keep = cache_dir / "ep7-a1-111-222.mp4"
    stale = cache_dir / "ep7-a2-111-222.mp4"
    other_ep = cache_dir / "ep8-a1-111-222.mp4"
    partial = cache_dir / "ep7-a2-111-222.mp4.partial"
    for path in (keep, stale, other_ep, partial):
        path.write_bytes(b"x")
    streaming_module._evict_other_episode_remuxes(cache_dir, 7, keep.name)
    assert keep.is_file()
    assert other_ep.is_file()
    assert partial.is_file()  # never evict in-flight partials
    assert not stale.exists()
