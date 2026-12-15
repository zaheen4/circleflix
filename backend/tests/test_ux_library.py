import collections
import shutil
from datetime import datetime, timezone
from pathlib import Path

import pytest

from app.api import library as library_api
from app.config import Settings
from app.db import get_session_factory
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Season,
    Title,
    TitleKind,
)


def _seed_title(name="Show", poster=None):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name=name, year=2020, poster_relpath=poster)
        session.add(title)
        session.flush()
        session.add(Season(title_id=title.id, number=1))
        session.add(Season(title_id=title.id, number=2))
        session.commit()
        session.refresh(title)
        return title.id
    finally:
        session.close()


def _seed_episode(
    title_id, season=1, number=1, status=EpisodeStatus.AVAILABLE, watched=False
):
    session = get_session_factory()()
    try:
        episode = Episode(
            title_id=title_id,
            season_number=season,
            number=number,
            name=f"E{number}",
            filename=f"show.s{season:02d}e{number:02d}.mkv",
            file_url="http://ftp6.circleftp.net/x.mkv",
            status=status,
            watched_at=datetime.now(timezone.utc) if watched else None,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        return episode.id
    finally:
        session.close()


def _seed_job(title_id, episode_id, dest, status=DownloadJobStatus.COMPLETE):
    session = get_session_factory()()
    try:
        job = DownloadJob(
            episode_id=episode_id,
            title_id=title_id,
            url="http://ftp6.circleftp.net/x.mkv",
            dest_path=str(dest),
            status=status,
            bytes_downloaded=10,
            total_bytes=10,
        )
        session.add(job)
        session.commit()
        session.refresh(job)
        return job.id
    finally:
        session.close()


def _write(path: Path, content=b"12345"):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(content)
    return path


# --------------------------------------------------------------------- stats


def test_library_stats_sums_existing_complete_files(client, tmp_path, monkeypatch):
    title_id = _seed_title()
    ep1 = _seed_episode(title_id, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    ep2 = _seed_episode(title_id, 1, 2, EpisodeStatus.DOWNLOADED)
    _seed_episode(title_id, 2, 1)
    library = tmp_path / "library"
    inside = _write(library / "TV" / "Show" / "a.mkv", b"x" * 100)
    missing = library / "TV" / "Show" / "missing.mkv"
    outside = _write(tmp_path / "outside.mkv", b"x" * 999)
    _seed_job(title_id, ep1, inside)
    _seed_job(title_id, ep2, missing)
    # Outside-library complete job must not count toward library_bytes.
    _seed_job(title_id, ep2, outside)

    usage = collections.namedtuple("usage", "total used free")(
        total=10_000, used=9_000, free=1_000
    )
    monkeypatch.setattr(shutil, "disk_usage", lambda p: usage)

    r = client.get("/api/library/stats")
    assert r.status_code == 200, r.text
    body = r.json()
    stream_cache_max = body.pop("stream_cache_max_bytes")
    assert body.pop("stream_cache_bytes") == 0
    assert stream_cache_max == client.app.state.stream_cache.max_bytes
    assert body == {
        "library_bytes": 100,
        "free_bytes": 1000,
        "total_bytes": 10000,
        "title_count": 1,
        "downloaded_episodes": 2,
        "watched_episodes": 1,
        # ep1 watched+downloaded with the existing 100-byte inside file.
        "watched_downloaded_bytes": 100,
        "watched_downloaded_count": 1,
        # ep2 unwatched+downloaded but its dest is outside/missing: counts, 0 bytes.
        "unwatched_downloaded_bytes": 0,
        "unwatched_downloaded_count": 1,
    }


def test_library_stats_reports_stream_cache_usage(client):
    manager = client.app.state.stream_cache
    cache_dir = Path(manager.cache_dir)
    cache_dir.mkdir(parents=True, exist_ok=True)
    (cache_dir / "ep1-a1-1-3.mp4").write_bytes(b"x" * 100)
    (cache_dir / "ep1-a1-1-3.mp4.partial").write_bytes(b"x" * 50)
    (cache_dir / "notes.txt").write_bytes(b"x" * 999)
    nested = cache_dir / "nested"
    nested.mkdir()
    (nested / "ep2-a1-1-3.mp4").write_bytes(b"x" * 777)

    r = client.get("/api/library/stats")
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["stream_cache_bytes"] == 150
    assert body["stream_cache_max_bytes"] == manager.max_bytes


def test_get_single_episode(client):
    title_id = _seed_title()
    ep = _seed_episode(title_id, 1, 3, EpisodeStatus.DOWNLOADED, watched=True)
    r = client.get(f"/api/episodes/{ep}")
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["id"] == ep
    assert body["title_id"] == title_id
    assert body["status"] == "downloaded"

    missing = client.get("/api/episodes/999999")
    assert missing.status_code == 404, missing.text


# ---------------------------------------------------------------- season watched


def test_season_watched_bulk_toggles_and_preserves_status(client):
    title_id = _seed_title()
    ep1 = _seed_episode(title_id, 1, 1, EpisodeStatus.DOWNLOADED)
    ep2 = _seed_episode(title_id, 1, 2)
    ep3 = _seed_episode(title_id, 2, 1)

    r = client.post(f"/api/titles/{title_id}/seasons/1/watched", json={"watched": True})
    assert r.status_code == 200, r.text
    assert r.json() == {"updated": 2, "watched": True}

    detail = client.get(f"/api/titles/{title_id}").json()
    by_id = {e["id"]: e for e in detail["episodes"]}
    assert by_id[ep1]["watched_at"] is not None
    assert by_id[ep1]["status"] == "downloaded"  # untouched
    assert by_id[ep2]["watched_at"] is not None
    assert by_id[ep2]["status"] == "available"
    assert by_id[ep3]["watched_at"] is None

    r = client.post(
        f"/api/titles/{title_id}/seasons/1/watched", json={"watched": False}
    )
    assert r.json() == {"updated": 2, "watched": False}
    detail = client.get(f"/api/titles/{title_id}").json()
    by_id = {e["id"]: e for e in detail["episodes"]}
    assert by_id[ep1]["watched_at"] is None
    assert by_id[ep1]["status"] == "downloaded"

    assert (
        client.post(
            "/api/titles/9999/seasons/1/watched", json={"watched": True}
        ).status_code
        == 404
    )


# --------------------------------------------------------------------- delete


def test_delete_title_keeps_files_by_default_and_unlinks_poster(
    client, tmp_path, monkeypatch
):
    posters = tmp_path / "posters"
    poster_file = _write(posters / "tvmaze-1.jpg", b"img")
    monkeypatch.setattr(Settings, "posters_dir", property(lambda self, p=posters: p))
    title_id = _seed_title(poster="data/posters/tvmaze-1.jpg")
    ep = _seed_episode(title_id, 1, 1, EpisodeStatus.DOWNLOADED)
    dest = _write(tmp_path / "library" / "TV" / "Show" / "a.mkv")
    _seed_job(title_id, ep, dest)

    r = client.delete(f"/api/titles/{title_id}")
    assert r.status_code == 200, r.text
    assert r.json() == {"deleted": True, "files_deleted": 0}
    assert dest.is_file()  # kept by default
    assert not poster_file.exists()  # artwork always unlinked
    assert client.get(f"/api/titles/{title_id}").status_code == 404
    assert client.get("/api/downloads").json() == []


def test_delete_title_with_files_removes_library_file_only(
    client, tmp_path, monkeypatch
):
    monkeypatch.setattr(
        Settings,
        "posters_dir",
        property(lambda self, p=tmp_path / "posters": p),
    )
    title_id = _seed_title()
    ep = _seed_episode(title_id, 1, 1, EpisodeStatus.DOWNLOADED)
    inside = _write(tmp_path / "library" / "TV" / "Show" / "a.mkv")
    outside = _write(tmp_path / "elsewhere" / "b.mkv")
    _seed_job(title_id, ep, inside)
    _seed_job(title_id, ep, outside)

    r = client.delete(f"/api/titles/{title_id}?delete_files=true")
    assert r.status_code == 200, r.text
    assert r.json()["files_deleted"] == 1
    assert not inside.exists()
    assert outside.exists()  # outside library_path: refused
    assert client.get("/api/titles").json() == []


def test_delete_unknown_title_404(client):
    assert client.delete("/api/titles/9999").status_code == 404
    assert client.delete("/api/titles/9999?delete_files=true").status_code == 404
