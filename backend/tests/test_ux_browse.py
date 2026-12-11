import asyncio
import json
from pathlib import Path

import httpx
import pytest

from app.api import sources as sources_api
from app.scraper.listing import parse_listing
from app.scraper.resolver import fetch_index_tree, parse_index_tree

FIXTURES = Path(__file__).parent / "fixtures"
INDEX_PAYLOAD = json.loads((FIXTURES / "index_links.json").read_text(encoding="utf-8"))

LISTING_HTML = """
<html><body><table>
  <tr><td><a href="Some.Movie.Folder/">Some.Movie.Folder</a></td><td>-</td></tr>
  <tr><td><a href="movie.2020.1080p.mkv">movie.2020.1080p.mkv</a></td><td>1.5G</td></tr>
  <tr><td><a href="Another%20Folder/">Another Folder</a></td><td>-</td></tr>
</table></body></html>
"""


def _mock_client(handler):
    return httpx.AsyncClient(transport=httpx.MockTransport(handler))


def test_parse_index_tree_groups_fixture():
    groups = parse_index_tree(INDEX_PAYLOAD)
    names = [g.name for g in groups]
    assert names[0] == "Movies"
    assert "TV Series" in names
    assert "Award Shows" in names
    assert "Games" in names
    assert names[-1] == "Other"
    movies = next(g for g in groups if g.name == "Movies")
    assert any(
        "Animation Movies" == r.name for r in movies.roots
    ), movies.roots
    tv = next(g for g in groups if g.name == "TV Series")
    assert any("ftp6.circleftp.net" in r.url for r in tv.roots)
    other = groups[-1]
    assert any(r.name == "Documentary" for r in other.roots)
    # Every leaf URL appears exactly once across groups.
    urls = [r.url for g in groups for r in g.roots]
    assert len(urls) == len(set(urls))
    assert all(u.startswith("http://") for u in urls)


def test_fetch_index_tree_live_and_fallback():
    def handler(request):
        assert request.url.path == "/api/index-links"
        return httpx.Response(200, json=INDEX_PAYLOAD)

    async def run_live():
        async with _mock_client(handler) as c:
            return await fetch_index_tree(client=c)

    groups = asyncio.run(run_live())
    assert any(g.name == "Movies" for g in groups)

    def boom(request):
        raise httpx.ConnectError("offline", request=request)

    async def run_fallback():
        async with _mock_client(boom) as c:
            return await fetch_index_tree(client=c)

    fallback = asyncio.run(run_fallback())
    urls = [r.url for g in fallback for r in g.roots]
    assert "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/" in urls
    group_names = {g.name for g in fallback}
    assert "Movies" in group_names and "TV Series" in group_names


def test_roots_endpoint_grouping(client, monkeypatch):
    async def fake_tree(client=None):
        async with _mock_client(
            lambda req: httpx.Response(200, json=INDEX_PAYLOAD)
        ) as c:
            return await fetch_index_tree(client=c)

    monkeypatch.setattr(sources_api, "fetch_index_tree", fake_tree)
    r = client.get("/api/sources/roots")
    assert r.status_code == 200, r.text
    roots = r.json()["roots"]
    assert roots
    assert all(set(root) == {"group", "name", "url"} for root in roots)
    groups = []
    for root in roots:
        if root["group"] not in groups:
            groups.append(root["group"])
    assert groups[0] == "Movies"
    assert "TV Series" in groups
    assert any(root["group"] == "TV Series" and "ftp6" in root["url"] for root in roots)


@pytest.mark.parametrize(
    "url",
    [
        "http://evil.com/FILE/",
        "https://circleftp.net.evil.com/",
        "ftp://ftp6.circleftp.net/FILE/",
        "file:///etc/passwd",
        "http://notcircleftp.net/",
    ],
)
def test_list_endpoint_host_guard(client, url):
    r = client.get("/api/sources/list", params={"url": url})
    assert r.status_code == 400, r.text
    assert "detail" in r.json()


def test_list_endpoint_ok_with_mock_transport(client, monkeypatch):
    seen = {}

    def handler(request):
        seen["url"] = str(request.url)
        return httpx.Response(200, text=LISTING_HTML)

    original = sources_api.fetch_folder_listing

    async def fake(url, client=None):
        async with _mock_client(handler) as c:
            return await original(url, client=c)

    monkeypatch.setattr(sources_api, "fetch_folder_listing", fake)
    r = client.get(
        "/api/sources/list",
        params={"url": "http://ftp6.circleftp.net/FILE/English%20Movies"},
    )
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["url"].endswith("/")
    names = [(e["name"], e["is_dir"]) for e in body["entries"]]
    assert ("Some.Movie.Folder", True) in names
    assert ("movie.2020.1080p.mkv", False) in names
    movie = next(e for e in body["entries"] if not e["is_dir"])
    assert movie["size_bytes"] == int(round(1.5 * 1024**3))
    assert movie["url"].endswith("movie.2020.1080p.mkv")


def test_list_endpoint_fetch_error_is_502(client, monkeypatch):
    def failing_handler(request):
        return httpx.Response(500, text="boom")

    original = sources_api.fetch_folder_listing

    async def fake2(url, client=None):
        async with _mock_client(failing_handler) as c:
            return await original(url, client=c)

    monkeypatch.setattr(sources_api, "fetch_folder_listing", fake2)
    r = client.get(
        "/api/sources/list",
        params={"url": "http://ftp9.circleftp.net/FILE/X/"},
    )
    assert r.status_code == 502, r.text
    assert "502" not in r.json()["detail"]  # detail is a human message
    assert "HTTP 500" in r.json()["detail"]


def test_fetch_folder_listing_parses_with_mock_transport():
    async def run():
        async with _mock_client(
            lambda req: httpx.Response(200, text=LISTING_HTML)
        ) as c:
            return await sources_api.fetch_folder_listing(
                "http://ftp6.circleftp.net/FILE/English%20Movies/", client=c
            )

    entries = asyncio.run(run())
    assert [(e.name, e.is_dir) for e in entries] == [
        ("Some.Movie.Folder", True),
        ("movie.2020.1080p.mkv", False),
        ("Another Folder", True),
    ]
    # And parse_listing itself agrees on the fixture HTML.
    parsed = parse_listing(
        LISTING_HTML, "http://ftp6.circleftp.net/FILE/English%20Movies/"
    )
    assert [e.name for e in parsed] == [e.name for e in entries]
