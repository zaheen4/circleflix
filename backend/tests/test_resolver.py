import asyncio
import json
from pathlib import Path

import httpx
import pytest

from app.scraper.listing import parse_listing
from app.scraper.naming import parse_episode_tag, parse_season_folders
from app.scraper.resolver import (
    INDEX_ROOTS,
    UnresolvableSourceError,
    fetch_index_roots,
    resolve_source_url,
    source_folders_from_post,
)

FIXTURES = Path(__file__).parent / "fixtures"

SERIES_ROOT = (
    "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"
    "Mr.%20Robot%20(TV%20Series%202015-2019)/"
)
S01_URL = SERIES_ROOT + "Mr.Robot.S01.1080p.BluRay.x264-ROVERS%5brartv%5d/"
FTP6_TV_ROOT = "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"


def _client(handler):
    return httpx.AsyncClient(transport=httpx.MockTransport(handler))


def test_parse_season_folders_from_series_root():
    entries = parse_listing(
        (FIXTURES / "mr_robot_series_root.html").read_text(encoding="utf-8"), SERIES_ROOT
    )
    seasons = parse_season_folders(entries)
    assert [number for number, _entry in seasons] == [1, 2, 3, 4]


def test_parse_season_folders_keeps_alternate_quality_same_season():
    """I-5: ALL season folders survive (dedupe exact URL only), including
    two Season 1 folders at different qualities."""
    from app.scraper.listing import DirEntry

    def folder(name):
        return DirEntry(
            name=name, url=f"http://ftp6.example/Show/{name}/", is_dir=True
        )

    entries = [
        folder("Season 1 720p"),
        folder("Season 1 1080p"),
        folder("Season 1 720p"),  # exact URL duplicate -> dropped
        folder("Season 2 720p"),
    ]
    seasons = parse_season_folders(entries)
    assert [(n, e.name) for n, e in seasons] == [
        (1, "Season 1 720p"),
        (1, "Season 1 1080p"),
        (2, "Season 2 720p"),
    ]


def test_resolve_series_root_fetches_alternate_quality_season_folders():
    """I-5: a root with Season 1 720p + Season 1 1080p resolves BOTH."""
    root_html = """
    <html><body><table>
      <tr><td><a href="Season%201%20720p/">Season 1 720p</a></td></tr>
      <tr><td><a href="Season%201%201080p/">Season 1 1080p</a></td></tr>
    </table></body></html>
    """
    low_html = """
    <html><body><table>
      <tr><td><a href="show.s01e01.720p.mkv">show.s01e01.720p.mkv</a></td>
          <td>800M</td></tr>
    </table></body></html>
    """
    high_html = """
    <html><body><table>
      <tr><td><a href="show.s01e01.1080p.mkv">show.s01e01.1080p.mkv</a></td>
          <td>1.5G</td></tr>
    </table></body></html>
    """
    root_url = "http://ftp6.circleftp.net/FILE/Show/"

    def handler(request: httpx.Request) -> httpx.Response:
        path = request.url.path
        if "720p" in path and path.endswith("/"):
            return httpx.Response(200, text=low_html)
        if "1080p" in path and path.endswith("/"):
            return httpx.Response(200, text=high_html)
        return httpx.Response(200, text=root_html)

    async def run():
        async with _client(handler) as client:
            return await resolve_source_url(root_url, client=client)

    folders = asyncio.run(run())
    assert len(folders) == 2
    assert "720p" in folders[0].base_url
    assert "1080p" in folders[1].base_url
    assert folders[0].entries[0].name == "show.s01e01.720p.mkv"
    assert folders[1].entries[0].name == "show.s01e01.1080p.mkv"


def test_resolve_direct_season_folder():
    html = (FIXTURES / "mr_robot_ftp6.html").read_text(encoding="utf-8")

    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, text=html)

    async def run():
        async with _client(handler) as client:
            return await resolve_source_url(S01_URL, client=client)

    folders = asyncio.run(run())
    assert len(folders) == 1
    folder = folders[0]
    assert folder.base_url == S01_URL
    assert folder.host == "ftp6.circleftp.net"
    assert folder.kind_guess == "tv"
    assert len(folder.entries) == 10
    assert all(not e.is_dir and e.name.endswith(".mkv") for e in folder.entries)


def test_resolve_series_root_recurses_into_seasons():
    series_html = (FIXTURES / "mr_robot_series_root.html").read_text(encoding="utf-8")
    s01_html = (FIXTURES / "mr_robot_ftp6.html").read_text(encoding="utf-8")

    def handler(request: httpx.Request) -> httpx.Response:
        # Season subfolders reuse the S01 capture; only the folder differs.
        if any(f"S0{number}" in request.url.path for number in (1, 2, 3, 4)):
            return httpx.Response(200, text=s01_html)
        return httpx.Response(200, text=series_html)

    async def run():
        async with _client(handler) as client:
            return await resolve_source_url(SERIES_ROOT, client=client)

    folders = asyncio.run(run())
    assert len(folders) == 4
    assert all(f.host == "ftp6.circleftp.net" and f.kind_guess == "tv" for f in folders)
    assert all(len(f.entries) == 10 for f in folders)
    assert "S01" in folders[0].base_url and "S04" in folders[-1].base_url


def test_resolve_direct_single_file_url():
    file_url = S01_URL + "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv"

    async def run():
        async with _client(lambda request: httpx.Response(404)) as client:
            return await resolve_source_url(file_url, client=client)

    folders = asyncio.run(run())
    assert len(folders) == 1
    assert folders[0].base_url == S01_URL
    assert folders[0].entries[0].name == "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv"


def test_content_link_resolves_to_mr_robot_via_posts_api():
    payload = json.loads((FIXTURES / "post_73467.json").read_text(encoding="utf-8"))

    def handler(request: httpx.Request) -> httpx.Response:
        if request.url.path == "/api/posts/73467":
            return httpx.Response(200, json=payload)
        return httpx.Response(404, json={"message": "nope"})

    async def run():
        async with _client(handler) as client:
            return await resolve_source_url(
                "http://new.circleftp.net/content/73467", client=client
            )

    folders = asyncio.run(run())
    # Spike finding: /api/posts/73467 is the ftp16 dubbed series (Seasons 1-3),
    # not the ftp6 folder. Season groups are preserved as separate folders.
    assert len(folders) == 3
    assert all(f.host == "ftp16.circleftp.net" for f in folders)
    assert all(f.kind_guess == "tv" for f in folders)
    assert "Season%201%201080p" in folders[0].base_url
    assert len(folders[0].entries) == 10
    first = folders[0].entries[0]
    assert first.name.startswith("Mr.Robot.S01E01") and first.name.endswith(".mkv")
    assert parse_episode_tag(first.name) == (1, 1)


def test_source_folders_from_movie_post_payload():
    payload = {
        "id": 1,
        "type": "movie",
        "title": "Some Movie (2020)",
        "content": [
            {
                "link": "http://ftp5.circleftp.net/FILE/English%20Movies/Some.Movie.2020.1080p.mkv",
                "title": "Some Movie",
            }
        ],
    }
    folders = source_folders_from_post(payload)
    assert len(folders) == 1
    assert folders[0].host == "ftp5.circleftp.net"
    assert folders[0].kind_guess == "movie"
    assert folders[0].entries[0].name == "Some.Movie.2020.1080p.mkv"
    assert folders[0].entries[0].size_bytes is None


def test_unresolvable_content_link_raises_clear_error():
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(404, json={"message": "ENOENT"})

    async def run():
        async with _client(handler) as client:
            return await resolve_source_url(
                "http://new.circleftp.net/content/73467", client=client
            )

    with pytest.raises(UnresolvableSourceError) as excinfo:
        asyncio.run(run())
    assert "folder" in str(excinfo.value).lower()


def test_resolve_unknown_host_raises_clear_error():
    async def run():
        return await resolve_source_url("https://example.com/some/folder/")

    with pytest.raises(UnresolvableSourceError) as excinfo:
        asyncio.run(run())
    assert "folder" in str(excinfo.value).lower()


def test_resolve_direct_folder_http_error_raises_clear_error():
    def handler(request: httpx.Request) -> httpx.Response:
        return httpx.Response(404, text="not found")

    async def run():
        async with _client(handler) as client:
            return await resolve_source_url(S01_URL, client=client)

    with pytest.raises(UnresolvableSourceError) as excinfo:
        asyncio.run(run())
    assert "folder" in str(excinfo.value).lower()


def test_fetch_index_roots_live_shape():
    payload = json.loads((FIXTURES / "index_links.json").read_text(encoding="utf-8"))

    def handler(request: httpx.Request) -> httpx.Response:
        assert request.url.path == "/api/index-links"
        return httpx.Response(200, json=payload)

    async def run():
        async with _client(handler) as client:
            return await fetch_index_roots(client=client)

    roots = asyncio.run(run())
    assert roots
    assert all(r.url.startswith("http://") for r in roots)
    assert all(r.link == r.url for r in roots)
    assert FTP6_TV_ROOT in [r.url for r in roots]


def test_fetch_index_roots_falls_back_offline():
    def handler(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("offline", request=request)

    async def run():
        async with _client(handler) as client:
            return await fetch_index_roots(client=client)

    roots = asyncio.run(run())
    assert roots == INDEX_ROOTS
    assert roots is not INDEX_ROOTS
    assert FTP6_TV_ROOT in [r.url for r in roots]
