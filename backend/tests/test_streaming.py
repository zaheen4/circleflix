"""Built-in player streaming: real ffmpeg on tiny lavfi clips."""

import asyncio
import json
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path

import httpx
import pytest
from fastapi.testclient import TestClient

from app.api import streaming as streaming_module
from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
    TitleKind,
)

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
            assert sub["convertible"] is True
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
            stream = client.get(f"/api/playback/{episode_id}/stream.mp4")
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
            # Tracks preflights ffmpeg for non-native files so the UI
            # can show install guidance instead of a codec error.
            tracks = client.get(f"/api/playback/{episode_id}/tracks")
            assert tracks.status_code == 503, tracks.text
            assert "ffmpeg" in tracks.json()["detail"]
            r = client.get(f"/api/playback/{episode_id}/stream.mp4")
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
            stream = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert stream.status_code == 404
    finally:
        reset_engine()


# ------------------------------------------------------- file-mode (stream.mp4)


def _counting_remux(monkeypatch):
    calls = []
    original = streaming_module._exec_remux

    async def spy(cmd, *args, **kwargs):
        calls.append(list(cmd))
        return await original(cmd, *args, **kwargs)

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
            # LRU touch: age the entry, cache-hit serve refreshes mtime.
            old_ns = 10**18
            os.utime(cache_file, ns=(old_ns, old_ns))
            again = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert again.status_code == 200
            assert again.content == r.content
            assert len(calls) == 1  # cache hit: ffmpeg not re-run
            assert cache_file.stat().st_mtime_ns > old_ns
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
            # No explicit audio: served directly, no remux, no cache.
            r = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert r.status_code == 200, r.text
            assert r.content == clips["mp4"].read_bytes()
            assert calls == []
            assert _cache_files(tmp_path) == []
            # Invalid audio index: validated before the native fast
            # path, same 422 as the remux path.
            r = client.get(f"/api/playback/{episode_id}/stream.mp4?audio=99")
            assert r.status_code == 422, r.text
            assert calls == []
            assert _cache_files(tmp_path) == []
    finally:
        reset_engine()


def test_native_mp4_nondefault_audio_remuxes(tmp_path, clips, monkeypatch):
    multi = tmp_path / "multi.mp4"
    _ffmpeg(
        [
            "-f",
            "lavfi",
            "-i",
            "testsrc2=size=320x180:rate=10:duration=2",
            "-f",
            "lavfi",
            "-i",
            "sine=frequency=440:sample_rate=48000:duration=2",
            "-f",
            "lavfi",
            "-i",
            "sine=frequency=880:sample_rate=48000:duration=2",
            "-map",
            "0:v:0",
            "-map",
            "1:a:0",
            "-map",
            "2:a:0",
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
            str(multi),
        ]
    )
    app = _make_app(tmp_path)
    episode_id = _seed_episode(multi, filename="multi.mp4")
    calls = _counting_remux(monkeypatch)
    try:
        with TestClient(app) as client:
            tracks = client.get(f"/api/playback/{episode_id}/tracks")
            assert tracks.status_code == 200, tracks.text
            audio_indexes = [t["index"] for t in tracks.json()["audio"]]
            assert len(audio_indexes) == 2
            default_index = audio_indexes[0]
            other_index = audio_indexes[1]
            # Default audio: served directly, no remux.
            r = client.get(
                f"/api/playback/{episode_id}/stream.mp4?audio={default_index}"
            )
            assert r.status_code == 200, r.text
            assert r.content == multi.read_bytes()
            assert calls == []
            # Non-default audio: must remux (a <video> element cannot
            # switch embedded MP4 audio tracks itself).
            r = client.get(f"/api/playback/{episode_id}/stream.mp4?audio={other_index}")
            assert r.status_code == 200, r.text
            assert len(calls) == 1
            assert f"0:{other_index}" in calls[0]
            assert _cache_files(tmp_path) != []
    finally:
        reset_engine()


def test_oversized_remux_retained_until_next_cap_pass(tmp_path, clips, monkeypatch):
    monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES", "10")
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream.mp4")
            assert r.status_code == 200, r.text
            assert len(r.content) > 10
            # Retained after serving (sequential Range requests during
            # playback must keep working), evictable on the next cap
            # pass where it is no longer the just-added file.
            cached = _cache_files(tmp_path)
            assert len(cached) == 1
            app.state.stream_cache.enforce_cap(keep_name="ep999-a1-1-1.mp4")
            assert _cache_files(tmp_path) == []
    finally:
        reset_engine()


def test_prepare_flow_status_until_done(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            status = client.get(f"/api/playback/{episode_id}/prepare-status")
            assert status.status_code == 200, status.text
            assert status.json()["state"] == "idle"

            started = client.post(f"/api/playback/{episode_id}/prepare")
            assert started.status_code == 200, started.text
            assert started.json()["state"] in ("running", "done")
            assert started.json()["native"] is False

            final = None
            for _ in range(100):
                status = client.get(f"/api/playback/{episode_id}/prepare-status")
                assert status.status_code == 200, status.text
                final = status.json()
                if final["state"] == "done":
                    break
                assert final["state"] == "running", final
                time.sleep(0.1)
            assert final is not None and final["state"] == "done", final
            assert final["percent"] == 100.0

            r = client.get(
                f"/api/playback/{episode_id}/stream.mp4",
                headers={"Range": "bytes=0-99"},
            )
            assert r.status_code == 206, r.text
            assert len(r.content) == 100
    finally:
        reset_engine()


def test_prepare_native_done_without_remux(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mp4"], filename="s01e01.mp4")
    calls = _counting_remux(monkeypatch)
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/playback/{episode_id}/prepare")
            assert r.status_code == 200, r.text
            body = r.json()
            assert body["state"] == "done"
            assert body["native"] is True
            assert calls == []
            assert _cache_files(tmp_path) == []
    finally:
        reset_engine()


def test_prepare_missing_ffmpeg_503(tmp_path, clips, monkeypatch):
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
            r = client.post(f"/api/playback/{episode_id}/prepare")
            assert r.status_code == 503, r.text
            assert "ffmpeg" in r.json()["detail"]
    finally:
        reset_engine()


def test_prepare_cancel_when_idle(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            r = client.request("DELETE", f"/api/playback/{episode_id}/prepare")
            assert r.status_code == 200, r.text
            assert r.json()["state"] == "idle"
    finally:
        reset_engine()


def test_prepare_invalid_audio_and_unknown_episode(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/playback/{episode_id}/prepare?audio=99")
            assert r.status_code == 422, r.text
            r = client.post("/api/playback/999999/prepare")
            assert r.status_code == 404, r.text
            r = client.get("/api/playback/999999/prepare-status")
            assert r.status_code == 404, r.text
            r = client.request("DELETE", "/api/playback/999999/prepare")
            assert r.status_code == 404, r.text
    finally:
        reset_engine()


def test_cancel_prepare_then_reprepare(tmp_path, clips, monkeypatch):
    manager = streaming_module.StreamCacheManager(
        cache_dir=tmp_path / "stream-cache", max_bytes=10**9
    )
    original_ensure = streaming_module._ensure_file_remux

    async def slow_ensure(**kwargs):
        await asyncio.sleep(60)
        return kwargs["cache_dir"] / "unused.mp4"  # pragma: no cover

    monkeypatch.setattr(streaming_module, "_ensure_file_remux", slow_ensure)

    async def main():
        name = await manager.start_prepare(
            episode_id=7,
            audio_index=1,
            source_path=clips["mkv"],
            ffmpeg="ffmpeg",
            duration_seconds=2,
        )
        assert manager.status_for_name(name)["state"] == "running"
        cancelled = await manager.cancel_prepare_name(name)
        assert cancelled["state"] == "cancelled"
        # Restore the real remux: re-preparing the same key must start
        # a fresh task, not reuse the cancelled one.
        monkeypatch.setattr(streaming_module, "_ensure_file_remux", original_ensure)
        name2 = await manager.start_prepare(
            episode_id=7,
            audio_index=1,
            source_path=clips["mkv"],
            ffmpeg="ffmpeg",
            duration_seconds=2,
        )
        assert name2 == name
        for _ in range(100):
            status = manager.status_for_name(name2)
            if status["state"] == "done":
                break
            await asyncio.sleep(0.1)
        assert manager.status_for_name(name2)["state"] == "done"

    asyncio.run(main())


def test_concurrent_oversized_prepares_evict_older(tmp_path, clips, monkeypatch):
    monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES", "10")
    app = _make_app(tmp_path)
    ep1 = _seed_episode(clips["mkv"])
    ep2 = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:

            def _prepare_until_done(ep):
                r = client.post(f"/api/playback/{ep}/prepare")
                assert r.status_code == 200, r.text
                for _ in range(100):
                    s = client.get(f"/api/playback/{ep}/prepare-status").json()
                    if s["state"] == "done":
                        return s
                    time.sleep(0.1)
                raise AssertionError(f"prepare for ep {ep} never finished: {s}")

            assert _prepare_until_done(ep1)["state"] == "done"
            assert _prepare_until_done(ep2)["state"] == "done"
            # Both files exceed the 10-byte cap on their own; the
            # second completion's cap pass evicts the older one.
            files = _cache_files(tmp_path)
            assert len(files) == 1
            assert f"ep{ep2}-" in files[0].name
            # Evicted preparation state is forgotten, not stuck done.
            s1 = client.get(f"/api/playback/{ep1}/prepare-status").json()
            assert s1["state"] == "idle"
    finally:
        reset_engine()


def test_progress_line_parsing():
    assert streaming_module._progress_seconds_from_line("out_time_ms=1500000") == 1.5
    assert streaming_module._progress_seconds_from_line("out_time_ms=0") == 0.0
    assert streaming_module._progress_seconds_from_line("frame=42") is None
    assert streaming_module._progress_seconds_from_line("out_time_ms=abc") is None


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

    async def failing(cmd, *args, **kwargs):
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


# ------------------------------------------- cache cap / purge / convertible


def _seed_cache_file(tmp_path, name, size=10, mtime_ns=None):
    path = tmp_path / "state" / "stream-cache" / name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(b"x" * size)
    if mtime_ns is not None:
        os.utime(path, ns=(mtime_ns, mtime_ns))
    return path


def test_stream_cache_max_bytes_env_parsing(monkeypatch):
    monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES", "12345")
    assert streaming_module._stream_cache_max_bytes_from_env() == 12345
    for invalid in ("0", "-5", "abc", "", "1.5"):
        monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES", invalid)
        assert streaming_module._stream_cache_max_bytes_from_env() is None
    monkeypatch.delenv("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES", raising=False)
    assert streaming_module._stream_cache_max_bytes_from_env() is None
    # Manager init reads the env when no explicit cap is given.
    monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES", "777")
    manager = streaming_module.StreamCacheManager(cache_dir=Path("unused-cache"))
    assert manager.max_bytes == 777


def test_machine_default_stream_cache_max_bytes(tmp_path, monkeypatch):
    import collections

    monkeypatch.delenv("CIRCLEFLIX_STREAM_CACHE_MAX_BYTES", raising=False)
    gib = 1024**3
    usage_type = collections.namedtuple("usage", "total used free")

    def _manager_with_free(free):
        monkeypatch.setattr(
            shutil, "disk_usage", lambda p: usage_type(total=free, used=0, free=free)
        )
        return streaming_module.StreamCacheManager(cache_dir=tmp_path / "stream-cache")

    # 5% of free, clamped to [2 GiB floor, 10 GiB ceiling]; the floor
    # itself never exceeds half the free space on a nearly-full disk.
    assert _manager_with_free(100 * gib).max_bytes == 5 * gib
    assert _manager_with_free(1024 * gib).max_bytes == 10 * gib
    assert _manager_with_free(10 * gib).max_bytes == 2 * gib
    assert _manager_with_free(1 * gib).max_bytes == 512 * 1024 * 1024

    def _raising_disk_usage(path):
        raise OSError("probe failed")

    monkeypatch.setattr(shutil, "disk_usage", _raising_disk_usage)
    manager = streaming_module.StreamCacheManager(cache_dir=tmp_path / "stream-cache")
    assert manager.max_bytes == streaming_module.DEFAULT_STREAM_CACHE_MAX_BYTES


def test_enforce_cap_evicts_lru_keeps_active_and_current(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=100)

    def _seed(name, mtime):
        path = cache_dir / name
        path.write_bytes(b"x" * 60)
        os.utime(path, ns=(mtime, mtime))
        return path

    base = time.time_ns()
    inflight = _seed("ep9-a1-1-60.mp4", base + 1_000)
    old1 = _seed("ep1-a1-1-60.mp4", base + 2_000)
    old2 = _seed("ep2-a1-1-60.mp4", base + 3_000)
    keep = _seed("ep3-a1-1-60.mp4", base + 4_000)
    manager.mark_active(inflight.name)
    manager.enforce_cap(keep_name=keep.name)
    # 240B total, cap 100: LRU victims old1+old2 evicted (120B left);
    # in-flight and current are protected even though still over cap.
    assert not old1.exists()
    assert not old2.exists()
    assert inflight.is_file()
    assert keep.is_file()


def test_enforce_cap_stops_once_under_cap(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=150)

    def _seed(name, mtime, size):
        path = cache_dir / name
        path.write_bytes(b"x" * size)
        os.utime(path, ns=(mtime, mtime))
        return path

    base = time.time_ns()
    old1 = _seed("ep1-a1-1-60.mp4", base + 1_000, 60)
    old2 = _seed("ep2-a1-1-60.mp4", base + 2_000, 60)
    keep = _seed("ep3-a1-1-60.mp4", base + 3_000, 60)
    manager.enforce_cap(keep_name=keep.name)
    # 180B -> evict oldest (120B <= 150) and stop.
    assert not old1.exists()
    assert old2.is_file()
    assert keep.is_file()


def test_startup_sweep_removes_leftover_partials(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    (cache_dir / "ep1-a1-1-2.mp4.partial").write_bytes(b"partial")
    kept = cache_dir / "ep1-a1-1-2.mp4"
    kept.write_bytes(b"done")
    streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=100)
    assert not (cache_dir / "ep1-a1-1-2.mp4.partial").exists()
    assert kept.is_file()


def test_purge_episode_only_that_episode_and_active_kept(tmp_path):
    cache_dir = tmp_path / "state" / "stream-cache"
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=10**9)
    ep1 = _seed_cache_file(tmp_path, "ep1-a1-1-2.mp4")
    ep1_partial = _seed_cache_file(tmp_path, "ep1-a2-1-2.mp4.partial")
    ep1_active = _seed_cache_file(tmp_path, "ep1-a9-1-2.mp4")
    ep12 = _seed_cache_file(tmp_path, "ep12-a1-1-2.mp4")
    manager.mark_active(ep1_active.name)
    removed = manager.purge_episode(1)
    assert removed == 2
    assert not ep1.exists()
    assert not ep1_partial.exists()
    assert ep1_active.is_file()  # in-flight protected
    assert ep12.is_file()  # ep12- is not ep1-


def test_purge_all_by_ids_and_everything(tmp_path):
    cache_dir = tmp_path / "state" / "stream-cache"
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=10**9)
    paths = [_seed_cache_file(tmp_path, f"ep{i}-a1-1-2.mp4") for i in (1, 2, 3)]
    assert manager.purge_all([1, 3]) == 2
    assert not paths[0].exists()
    assert paths[1].is_file()
    assert not paths[2].exists()
    assert manager.purge_all() == 1
    assert _cache_files(tmp_path) == []


def test_find_tool_resolution_order(tmp_path, monkeypatch):
    exe_name = "ffmpeg.exe" if os.name == "nt" else "ffmpeg"
    monkeypatch.delenv("CIRCLEFLIX_FFMPEG", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_FFPROBE", raising=False)
    monkeypatch.setattr(sys, "frozen", False, raising=False)
    monkeypatch.setattr(shutil, "which", lambda name: None)

    # Nothing anywhere -> None.
    assert streaming_module._find_tool("ffmpeg") is None

    # PATH fallback.
    monkeypatch.setattr(
        shutil, "which", lambda name: f"/usr/bin/{name}" if name == "ffmpeg" else None
    )
    assert streaming_module._find_tool("ffmpeg") == "/usr/bin/ffmpeg"
    assert streaming_module._find_tool("ffprobe") is None

    # Bundled beside a frozen exe wins over PATH (folder layout first,
    # then beside-the-exe layout).
    monkeypatch.setattr(sys, "frozen", True, raising=False)
    monkeypatch.setattr(sys, "executable", str(tmp_path / "CircleFlix"))
    bundled_dir = tmp_path / "ffmpeg"
    bundled_dir.mkdir()
    bundled = bundled_dir / exe_name
    bundled.write_bytes(b"fake")
    assert streaming_module._find_tool("ffmpeg") == str(bundled)
    bundled.unlink()
    # Beside-the-exe layout in a fresh exe dir (on Linux the exe name
    # "ffmpeg" would collide with the folder layout above).
    exe_dir2 = tmp_path / "app2"
    exe_dir2.mkdir()
    monkeypatch.setattr(sys, "executable", str(exe_dir2 / "CircleFlix"))
    beside = exe_dir2 / exe_name
    beside.write_bytes(b"fake")
    assert streaming_module._find_tool("ffmpeg") == str(beside)

    # Env override (explicit path) wins over bundled.
    monkeypatch.setattr(shutil, "which", lambda name: None)
    override = tmp_path / "my-ffmpeg"
    override.write_bytes(b"fake")
    monkeypatch.setenv("CIRCLEFLIX_FFMPEG", str(override))
    assert streaming_module._find_tool("ffmpeg") == str(override)


def test_stream_cache_max_age_env_parsing(monkeypatch):
    default = streaming_module.DEFAULT_STREAM_CACHE_MAX_AGE_SECONDS
    monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS", "3600")
    assert streaming_module._stream_cache_max_age_seconds_from_env() == 3600
    for invalid in ("0", "-5", "abc", "", "1.5"):
        monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS", invalid)
        assert streaming_module._stream_cache_max_age_seconds_from_env() == default
    monkeypatch.delenv("CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS", raising=False)
    assert streaming_module._stream_cache_max_age_seconds_from_env() == default
    # Manager init reads the env when no explicit age is given.
    monkeypatch.setenv("CIRCLEFLIX_STREAM_CACHE_MAX_AGE_SECONDS", "7200")
    manager = streaming_module.StreamCacheManager(cache_dir=Path("unused-cache"))
    assert manager.max_age_seconds == 7200


def test_active_refcount_protects_until_last_release(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=10**9)
    cache_dir.mkdir(parents=True, exist_ok=True)
    cached = cache_dir / "ep1-a1-1-10.mp4"
    cached.write_bytes(b"x" * 10)
    manager.mark_active(cached.name)
    manager.mark_active(cached.name)
    manager.unmark_active(cached.name)
    # One serve still holds a reference: purge must skip it.
    assert manager.purge_episode(1) == 0
    assert cached.is_file()
    manager.unmark_active(cached.name)
    assert manager.purge_episode(1) == 1
    assert not cached.exists()


def test_active_partial_protected_by_final_key(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=10)
    cache_dir.mkdir(parents=True, exist_ok=True)
    final = cache_dir / "ep1-a1-1-10.mp4"
    partial = cache_dir / "ep1-a1-1-10.mp4.partial"
    final.write_bytes(b"x" * 10)
    partial.write_bytes(b"x" * 10)
    manager.mark_active(final.name)
    # The remux in flight holds the final name; its growing .partial
    # must be equally protected from cap eviction and purge.
    manager.enforce_cap(keep_name="ep9-a1-1-10.mp4")
    assert partial.is_file()
    assert manager.purge_episode(1) == 0
    assert partial.is_file()
    manager.unmark_active(final.name)
    assert manager.purge_episode(1) == 2


def test_release_cached_file_only_drops_reference(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=10**9)
    cache_dir.mkdir(parents=True, exist_ok=True)
    cached = cache_dir / "ep1-a1-1-10.mp4"
    cached.write_bytes(b"x" * 10)
    manager.mark_active(cached.name)
    manager.mark_active(cached.name)
    streaming_module._release_cached_file(manager, cached)
    assert cached.is_file()
    assert manager._is_active(cached.name)
    streaming_module._release_cached_file(manager, cached)
    assert cached.is_file()  # retained; eviction is cap's job, not release's
    assert not manager._is_active(cached.name)


def test_serving_response_releases_reference_on_send_failure(tmp_path, monkeypatch):
    cache_dir = tmp_path / "stream-cache"
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=10**9)
    cache_dir.mkdir(parents=True, exist_ok=True)
    cached = cache_dir / "ep1-a1-1-10.mp4"
    cached.write_bytes(b"x" * 10)
    manager.mark_active(cached.name)
    response = streaming_module._ServingFileResponse(
        cached, media_type="video/mp4", manager=manager
    )

    # Simulate a failed/cancelled send at the parent-class boundary:
    # our subclass must still release the reference exactly once.
    async def failing_call(self, scope, receive, send):
        raise RuntimeError("client disconnected")

    monkeypatch.setattr(streaming_module.FileResponse, "__call__", failing_call)

    async def main():
        async def receive():
            return {"type": "http.request", "body": b""}

        async def send(message):
            return None

        try:
            await response(
                {"type": "http", "method": "GET", "headers": []}, receive, send
            )
        except RuntimeError:
            return True
        return False

    assert asyncio.run(main()) is True
    # Reference released despite the failed send (no permanent leak).
    assert not manager._is_active(cached.name)


def test_child_registry_tokens_do_not_cross_terminate(tmp_path):
    import types

    manager = streaming_module.StreamCacheManager(
        cache_dir=tmp_path / "stream-cache", max_bytes=10**9
    )
    fake_remux = types.SimpleNamespace(returncode=0, pid=111)
    fake_subs = types.SimpleNamespace(returncode=0, pid=222)

    async def main():
        await manager.register(5, fake_remux)
        await manager.register_child("subs:5:1", fake_subs)
        assert manager.get(5) is fake_remux
        await manager.retire_child("subs:5:1", fake_subs)
        assert manager.get(5) is fake_remux  # remux child untouched
        await manager.retire(5, fake_remux)
        assert manager.get(5) is None

    asyncio.run(main())


def test_registry_cache_name_tokens_coexist(tmp_path):
    import types

    manager = streaming_module.StreamCacheManager(
        cache_dir=tmp_path / "stream-cache", max_bytes=10**9
    )
    fake_a1 = types.SimpleNamespace(returncode=0, pid=111)
    fake_a2 = types.SimpleNamespace(returncode=0, pid=222)

    async def main():
        await manager.register(5, fake_a1, cache_name="ep5-a1-1-10.mp4")
        await manager.register(5, fake_a2, cache_name="ep5-a2-1-10.mp4")
        # Different-audio remuxes of one episode coexist: neither
        # registration terminated the other (both still registered).
        assert manager._procs.get("remux:ep5-a1-1-10.mp4") is fake_a1
        assert manager._procs.get("remux:ep5-a2-1-10.mp4") is fake_a2
        assert manager.get(5) is not None
        await manager.retire(5, fake_a1, cache_name="ep5-a1-1-10.mp4")
        assert manager._procs.get("remux:ep5-a1-1-10.mp4") is None
        assert manager._procs.get("remux:ep5-a2-1-10.mp4") is fake_a2

    asyncio.run(main())


def test_evict_other_remuxes_keeps_active_serves(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=10**9)
    keep = cache_dir / "ep7-a1-1-10.mp4"
    active = cache_dir / "ep7-a2-1-10.mp4"
    stale = cache_dir / "ep7-a1-2-10.mp4"
    for path in (keep, active, stale):
        path.write_bytes(b"x" * 10)
    manager.mark_active(active.name)
    streaming_module._evict_other_episode_remuxes(cache_dir, 7, keep.name, manager)
    assert keep.is_file()
    assert active.is_file()  # in-use serve protected
    assert not stale.exists()


def test_enforce_cap_counts_partials(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=100)
    base = time.time_ns()
    partial = cache_dir / "ep1-a1-1-60.mp4.partial"
    partial.write_bytes(b"x" * 60)
    os.utime(partial, ns=(base + 1_000, base + 1_000))
    keep = cache_dir / "ep2-a1-1-60.mp4"
    keep.write_bytes(b"x" * 60)
    os.utime(keep, ns=(base + 2_000, base + 2_000))
    manager.enforce_cap(keep_name=keep.name)
    # 60 (partial) + 60 (keep) = 120 > 100: the partial counts and is
    # the LRU victim.
    assert not partial.exists()
    assert keep.is_file()


def test_expired_remux_swept_at_startup_and_enforce(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    day_ns = 24 * 60 * 60 * 1_000_000_000
    now_ns = time.time_ns()

    def _seed(name, mtime):
        path = cache_dir / name
        path.write_bytes(b"x" * 10)
        os.utime(path, ns=(mtime, mtime))
        return path

    expired = _seed("ep1-a1-1-10.mp4", now_ns - 8 * day_ns)
    recent = _seed("ep2-a1-1-10.mp4", now_ns)
    manager = streaming_module.StreamCacheManager(
        cache_dir=cache_dir, max_bytes=10**9, max_age_seconds=3600
    )
    assert not expired.exists()  # startup sweep
    assert recent.is_file()

    expired2 = _seed("ep3-a1-1-10.mp4", now_ns - 8 * day_ns)
    active_expired = _seed("ep4-a1-1-10.mp4", now_ns - 8 * day_ns)
    manager.mark_active(active_expired.name)
    manager.enforce_cap(keep_name=recent.name)
    assert not expired2.exists()  # post-remux sweep
    assert active_expired.is_file()  # in-flight protected
    assert recent.is_file()


def test_enforce_cap_evicts_watched_before_unwatched(tmp_path):
    cache_dir = tmp_path / "stream-cache"
    cache_dir.mkdir(parents=True)
    manager = streaming_module.StreamCacheManager(cache_dir=cache_dir, max_bytes=130)
    base = time.time_ns()

    def _seed(name, mtime):
        path = cache_dir / name
        path.write_bytes(b"x" * 60)
        os.utime(path, ns=(mtime, mtime))
        return path

    unwatched_oldest = _seed("ep2-a1-1-60.mp4", base + 1_000)
    watched_newest = _seed("ep1-a1-1-60.mp4", base + 3_000)
    keep = _seed("ep3-a1-1-60.mp4", base + 2_000)
    manager.enforce_cap(keep_name=keep.name, watched_episode_ids={1})
    # 180B -> cap 130 needs one eviction: watched goes first despite
    # being the newest file; plain LRU would have taken ep2.
    assert not watched_newest.exists()
    assert unwatched_oldest.is_file()
    assert keep.is_file()


def test_subtitle_convertible_matrix_via_fake_probe(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    codecs = [
        "subrip",
        "ass",
        "ssa",
        "mov_text",
        "webvtt",
        "text",
        "pgssub",
        "hdmv_pgsub",
        "unknownxyz",
        "",
    ]
    payload = {
        "streams": [
            {"index": 0, "codec_name": "h264", "codec_type": "video"},
            {"index": 1, "codec_name": "aac", "codec_type": "audio"},
        ]
        + [
            {"index": 2 + i, "codec_name": codec, "codec_type": "subtitle"}
            for i, codec in enumerate(codecs)
        ],
        "format": {"format_name": "matroska,webm"},
    }

    async def fake_probe(path):
        return payload

    monkeypatch.setattr(streaming_module, "_probe", fake_probe)
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/tracks")
            assert r.status_code == 200, r.text
            subs = r.json()["subtitles"]
            assert [s["convertible"] for s in subs] == [True] * 6 + [False] * 4
            assert "convertible" not in r.json()["audio"][0]
    finally:
        reset_engine()


def _seed_downloaded_in_library(tmp_path):
    lib_file = tmp_path / "library" / "TV" / "Show" / "a.mkv"
    lib_file.parent.mkdir(parents=True, exist_ok=True)
    lib_file.write_bytes(b"x" * 100)
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name="Show", year=2026)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=1,
            name="eps1",
            filename="a.mkv",
            status=EpisodeStatus.DOWNLOADED,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        session.refresh(title)
        session.add(
            DownloadJob(
                episode_id=episode.id,
                title_id=title.id,
                url="http://ftp6.example/a.mkv",
                dest_path=str(lib_file),
                status=DownloadJobStatus.COMPLETE,
            )
        )
        session.commit()
        return title.id, episode.id, lib_file
    finally:
        session.close()


def test_delete_files_purges_stream_cache(tmp_path):
    app = _make_app(tmp_path)
    title_id, episode_id, lib_file = _seed_downloaded_in_library(tmp_path)
    cache_file = _seed_cache_file(tmp_path, f"ep{episode_id}-a1-111-222.mp4")
    try:
        with TestClient(app) as client:
            r = client.post(
                "/api/library/delete-files",
                json={"scope": "unwatched", "title_id": title_id},
            )
            assert r.status_code == 200, r.text
            assert r.json()["deleted_files"] == 1
            assert not lib_file.exists()
            assert not cache_file.exists()
        session = get_session_factory()()
        try:
            ep = session.get(Episode, episode_id)
            assert str(getattr(ep.status, "value", ep.status)) == "available"
        finally:
            session.close()
    finally:
        reset_engine()


def test_delete_title_purges_cache_even_when_files_kept(tmp_path):
    app = _make_app(tmp_path)
    title_id, episode_id, lib_file = _seed_downloaded_in_library(tmp_path)
    cache_file = _seed_cache_file(tmp_path, f"ep{episode_id}-a1-111-222.mp4")
    other_cache = _seed_cache_file(tmp_path, "ep999-a1-111-222.mp4")
    try:
        with TestClient(app) as client:
            r = client.delete(f"/api/titles/{title_id}")
            assert r.status_code == 200, r.text
            assert r.json() == {"deleted": True, "files_deleted": 0}
            assert lib_file.is_file()  # files kept by default...
            assert not cache_file.exists()  # ...but derived cache purged
            assert other_cache.is_file()
            assert client.get(f"/api/titles/{title_id}").status_code == 404
    finally:
        reset_engine()


def _sleep_ffmpeg_script(tmp_path):
    script = tmp_path / "fake-ffmpeg-sleep.py"
    script.write_text(
        "#!/usr/bin/env python3\n"
        "import sys, time\n"
        "from pathlib import Path\n"
        "out = Path(sys.argv[-1])\n"
        "out.parent.mkdir(parents=True, exist_ok=True)\n"
        "out.write_bytes(b'partial')\n"
        "time.sleep(60)\n",
        encoding="utf-8",
    )
    script.chmod(0o755)
    return str(script)


@pytest.mark.skipif(
    sys.platform.startswith("win"), reason="sleep script is POSIX-executable only"
)
def test_remux_disconnect_reaps_child_and_cleans_partial(tmp_path, clips, monkeypatch):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    manager = app.state.stream_cache
    script = _sleep_ffmpeg_script(tmp_path)
    real_which = shutil.which
    monkeypatch.setattr(
        shutil,
        "which",
        lambda name, *a, **kw: (
            script if name == "ffmpeg" else real_which(name, *a, **kw)
        ),
    )
    try:

        async def main():
            transport = httpx.ASGITransport(app=app)
            async with httpx.AsyncClient(
                transport=transport, base_url="http://testserver"
            ) as client:
                task = asyncio.create_task(
                    client.get(f"/api/playback/{episode_id}/stream.mp4")
                )
                proc = None
                for _ in range(200):
                    proc = manager.get(episode_id)
                    if proc is not None:
                        break
                    await asyncio.sleep(0.05)
                assert proc is not None, "remux child never registered"
                task.cancel()
                results = await asyncio.wait_for(
                    asyncio.gather(task, return_exceptions=True), timeout=10
                )
                # Shielded reaping completes in the background; poll
                # while the loop is alive (bounded).
                for _ in range(100):
                    if proc.returncode is not None and manager.get(episode_id) is None:
                        break
                    await asyncio.sleep(0.05)
                return proc, results

        proc, results = asyncio.run(main())
        assert isinstance(results[0], asyncio.CancelledError), (
            f"unexpected disconnect outcome: {results!r}"
        )
        assert proc.returncode is not None
        assert manager.get(episode_id) is None
        assert _cache_files(tmp_path) == []  # no partial, no final
    finally:
        reset_engine()


@pytest.mark.skipif(
    sys.platform.startswith("win"), reason="sleep script is POSIX-executable only"
)
def test_manager_shutdown_kills_active_remux(tmp_path, clips):
    manager = streaming_module.StreamCacheManager(
        cache_dir=tmp_path / "state" / "stream-cache", max_bytes=10**9
    )
    script = _sleep_ffmpeg_script(tmp_path)

    async def main():
        task = asyncio.create_task(
            streaming_module._ensure_file_remux(
                cache_dir=manager.cache_dir,
                episode_id=42,
                audio_index=1,
                source_path=clips["mkv"],
                ffmpeg=script,
                manager=manager,
            )
        )
        proc = None
        for _ in range(200):
            proc = manager.get(42)
            if proc is not None:
                break
            await asyncio.sleep(0.05)
        assert proc is not None, "remux child never registered"
        await manager.shutdown()
        results = await asyncio.wait_for(
            asyncio.gather(task, return_exceptions=True), timeout=10
        )
        return proc, results

    proc, results = asyncio.run(main())
    assert proc.returncode is not None
    assert isinstance(results[0], Exception)
    assert list((tmp_path / "state" / "stream-cache").glob("*.partial")) == []
    assert list((tmp_path / "state" / "stream-cache").glob("*.mp4")) == []


def test_pipe_stream_endpoint_removed_404(tmp_path, clips):
    app = _make_app(tmp_path)
    episode_id = _seed_episode(clips["mkv"])
    try:
        with TestClient(app) as client:
            r = client.get(f"/api/playback/{episode_id}/stream?start=5&audio=1")
            assert r.status_code == 404, r.text
            assert client.get(f"/api/playback/{episode_id}/stream").status_code == 404
    finally:
        reset_engine()
