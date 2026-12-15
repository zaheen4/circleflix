"""Built-in player streaming spike: real ffmpeg on tiny lavfi clips."""

import shutil
import subprocess
import time

import pytest
from fastapi.testclient import TestClient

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
