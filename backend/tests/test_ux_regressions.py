"""Regression tests: SSRF redirects, bounded scan walk, import
rollback cleanup, delete ordering."""

import asyncio
import shutil
from pathlib import Path

import httpx
import pytest

from app.api import imports as imports_api
from app.api import sources as sources_api
from app.db import get_session_factory
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
    TitleKind,
)
from app.scraper.resolver import fetch_index_tree

LISTING_HTML = """
<html><body><table>
  <tr><td><a href="movie.2020.1080p.mkv">movie.2020.1080p.mkv</a></td><td>1.5G</td></tr>
</table></body></html>
"""


def _mock_client(handler):
    return httpx.AsyncClient(transport=httpx.MockTransport(handler))


def _patch_listing_fetch(monkeypatch, handler):
    original = sources_api.fetch_folder_listing

    async def fake(url, client=None):
        async with _mock_client(handler) as c:
            return await original(url, client=c)

    monkeypatch.setattr(sources_api, "fetch_folder_listing", fake)


# ------------------------------------------------------- browse redirect guard


def test_browse_redirect_to_loopback_blocked_and_never_fetched(client, monkeypatch):
    calls = {"internal": 0, "total": 0}

    def handler(request):
        calls["total"] += 1
        if request.url.host == "127.0.0.1":
            calls["internal"] += 1
            return httpx.Response(200, text=LISTING_HTML)
        return httpx.Response(
            302, headers={"Location": "http://127.0.0.1:9/internal/secret"}
        )

    _patch_listing_fetch(monkeypatch, handler)
    r = client.get(
        "/api/sources/list",
        params={"url": "http://ftp6.circleftp.net/FILE/Movies/"},
    )
    assert r.status_code == 400, r.text
    assert calls["internal"] == 0
    assert calls["total"] == 1  # only the initial circleftp fetch


def test_browse_redirect_circleftp_to_circleftp_followed(client, monkeypatch):
    def handler(request):
        if "ftp6" in request.url.host:
            return httpx.Response(
                302,
                headers={
                    "Location": "http://ftp9.circleftp.net/FILE/Movies/"
                },
            )
        return httpx.Response(200, text=LISTING_HTML)

    _patch_listing_fetch(monkeypatch, handler)
    r = client.get(
        "/api/sources/list",
        params={"url": "http://ftp6.circleftp.net/FILE/Movies/"},
    )
    assert r.status_code == 200, r.text
    entries = r.json()["entries"]
    assert [e["name"] for e in entries] == ["movie.2020.1080p.mkv"]


def test_browse_redirect_loop_errors_after_bounded_hops(client, monkeypatch):
    calls = {"total": 0}

    def handler(request):
        calls["total"] += 1
        return httpx.Response(302, headers={"Location": request.url})

    _patch_listing_fetch(monkeypatch, handler)
    r = client.get(
        "/api/sources/list",
        params={"url": "http://ftp6.circleftp.net/FILE/Movies/"},
    )
    assert r.status_code == 502, r.text
    # Initial fetch + at most 5 followed redirects.
    assert calls["total"] <= 6


def test_index_tree_redirect_to_loopback_blocked_falls_back():
    calls = {"internal": 0}

    def handler(request):
        if request.url.host == "127.0.0.1":
            calls["internal"] += 1
            return httpx.Response(
                200,
                json={
                    "indexLinks": [
                        {"name": "Evil", "link": "http://127.0.0.1/evil/"}
                    ]
                },
            )
        return httpx.Response(
            302, headers={"Location": "http://127.0.0.1:9/api/index-links"}
        )

    async def run():
        async with _mock_client(handler) as c:
            return await fetch_index_tree(client=c)

    groups = asyncio.run(run())
    assert calls["internal"] == 0
    urls = [root.url for g in groups for root in g.roots]
    assert "http://127.0.0.1/evil/" not in urls
    assert any(g.name == "Movies" for g in groups)  # embedded fallback


# ------------------------------------------------------- import scan depth limit


@pytest.fixture()
def home(tmp_path, monkeypatch):
    monkeypatch.setattr(imports_api, "_home", lambda: tmp_path)
    return tmp_path


def _write(path: Path, content=b"x" * 10):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(content)
    return path


def test_scan_depth_limit_and_symlink_escape_excluded(client, home):
    videos = home / "Downloads" / "Videos"
    _write(videos / "top.mkv")
    _write(videos / "a" / "b" / "c" / "depth3.mkv")  # depth 3: allowed
    _write(videos / "a" / "b" / "c" / "d" / "depth4.mkv")  # depth 4: pruned
    _write(videos / "a" / "b" / "c" / "d" / "e" / "depth5.mkv")
    _write(videos / ".hidden" / "secret.mkv")
    outside = _write(home / "outside-target.mkv")
    (videos / "linked.mkv").symlink_to(outside)

    r = client.post("/api/import/scan", json={})
    assert r.status_code == 200, r.text
    names = {Path(i["path"]).name for i in r.json()["items"]}
    assert names == {"top.mkv", "depth3.mkv"}


# ------------------------------------------------------- import rollback cleanup


def _seed_episode():
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name="Show", year=2020)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=2,
            name="Show.S01E02",
            filename="Show.S01E02.1080p.mkv",
            file_url="http://ftp6.circleftp.net/x.mkv",
            size_bytes=1000,
            status=EpisodeStatus.AVAILABLE,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        return episode.id
    finally:
        session.close()


def test_import_mid_move_failure_cleans_partial_dest_and_retry(
    client, home, tmp_path, monkeypatch
):
    episode_id = _seed_episode()
    src = _write(home / "Downloads" / "Videos" / "Show.S01E02.1080p.mkv")
    dest = (
        tmp_path
        / "library" / "TV" / "Show (2020)" / "Season 01"
        / "Show.S01E02.1080p.mkv"
    )
    real_move = shutil.move

    def failing_move(src_path, dst_path, *args, **kwargs):
        Path(dst_path).parent.mkdir(parents=True, exist_ok=True)
        Path(dst_path).write_bytes(b"partial")
        raise OSError("simulated mid-move failure")

    monkeypatch.setattr(imports_api.shutil, "move", failing_move)
    r = client.post(
        "/api/import/commit",
        json={"items": [{"src_path": str(src), "episode_id": episode_id}]},
    )
    assert r.status_code == 200, r.text
    [result] = r.json()["results"]
    assert result["ok"] is False
    assert "mid-move" in result["error"]
    assert src.exists()  # source intact
    assert not dest.exists()  # partial destination cleaned up

    monkeypatch.setattr(imports_api.shutil, "move", real_move)
    r = client.post(
        "/api/import/commit",
        json={"items": [{"src_path": str(src), "episode_id": episode_id}]},
    )
    assert r.status_code == 200, r.text
    [result] = r.json()["results"]
    assert result["ok"] is True, result
    assert dest.is_file()
    assert not src.exists()


# ------------------------------------------------------- delete commit-before-unlink ordering


def test_delete_unlinks_only_after_rows_committed(client, tmp_path, monkeypatch):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name="Show", year=2020)
        session.add(title)
        session.flush()
        title_id = title.id
        episode = Episode(
            title_id=title_id,
            season_number=1,
            number=1,
            name="E1",
            filename="a.mkv",
            file_url="http://ftp6.circleftp.net/x.mkv",
            status=EpisodeStatus.DOWNLOADED,
        )
        session.add(episode)
        session.flush()
        dest = tmp_path / "library" / "TV" / "Show" / "a.mkv"
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(b"data")
        session.add(
            DownloadJob(
                episode_id=episode.id,
                title_id=title_id,
                url="http://ftp6.circleftp.net/x.mkv",
                dest_path=str(dest),
                status=DownloadJobStatus.COMPLETE,
                total_bytes=4,
            )
        )
        session.commit()
    finally:
        session.close()

    observed = {}

    def failing_unlink(self, *args, **kwargs):
        probe = get_session_factory()()
        try:
            observed["title_exists_at_unlink"] = (
                probe.get(Title, title_id) is not None
            )
        finally:
            probe.close()
        raise OSError("unlink blocked")

    monkeypatch.setattr(Path, "unlink", failing_unlink)
    r = client.delete(f"/api/titles/{title_id}?delete_files=true")
    assert r.status_code == 200, r.text
    assert r.json() == {"deleted": True, "files_deleted": 0}
    assert client.get(f"/api/titles/{title_id}").status_code == 404
    # The file unlink was attempted only after the rows were committed.
    assert observed["title_exists_at_unlink"] is False
