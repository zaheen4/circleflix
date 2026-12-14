"""Bridge round: posts search, size enrichment, poster fallback, politeness.

All offline via httpx.MockTransport / monkeypatched collaborators.
"""

import asyncio
import json
from pathlib import Path
from urllib.parse import quote, unquote, urlsplit

import httpx
import pytest

from app.api import sources as sources_api
from app.scraper import posts as posts_module
from app.scraper import resolver
from app.scraper.listing import DirEntry
from app.scraper.posts import (
    PostSummary,
    PostsApiError,
    ensure_circleftp_poster,
    fetch_poster_bytes,
    search_posts,
)
from app.scraper.resolver import (
    CIRCLEFLIX_UA,
    SourceFolder,
    fetch_index_tree,
    get_with_guarded_redirects,
    resolve_source_url,
)

FIXTURES = Path(__file__).parent / "fixtures"
INDEX_PAYLOAD = json.loads((FIXTURES / "index_links.json").read_text(encoding="utf-8"))


def _mock_client(handler):
    return httpx.AsyncClient(transport=httpx.MockTransport(handler))


def _run(coro):
    return asyncio.run(coro)


# --------------------------------------------------------------------- search


def test_search_posts_maps_fields_sends_ua_and_validates_image():
    seen = []

    def handler(request):
        seen.append(request)
        return httpx.Response(
            200,
            json={
                "posts": [
                    {
                        "id": 89891,
                        "name": "Breaking Bad",
                        "year": "2008",
                        "quality": "1080p",
                        "type": "series",
                        "image": "bb-poster.jpeg",
                        "categories": [
                            {"id": 1, "name": "TV Series"},
                            {"id": 2, "name": "Drama"},
                            "Featured",
                        ],
                    },
                    {
                        "id": 88283,
                        "title": "How To Train Your Dragon",
                        "year": "",
                        "quality": "",
                        "type": "singleVideo",
                        "image": "../evil.jpg",
                        "categories": [],
                    },
                    {"name": "no id - skipped"},
                ]
            },
        )

    async def run():
        async with _mock_client(handler) as client:
            return await search_posts("Breaking Bad", client=client)

    results = _run(run())
    assert len(seen) == 1
    request = seen[0]
    assert request.url.path == "/api/posts"
    assert request.url.params["searchTerm"] == "Breaking Bad"
    assert request.url.params["order"] == "desc"
    assert request.headers["user-agent"] == resolver._HEADER_UA
    assert CIRCLEFLIX_UA.startswith("CircleFlix/0.2")

    assert len(results) == 2
    bb, dragon = results
    assert bb.post_id == 89891
    assert bb.name == "Breaking Bad"
    assert bb.year == "2008"
    assert bb.quality == "1080p"
    assert bb.type == "series"
    assert bb.image_url == "http://new.circleftp.net:5000/uploads/bb-poster.jpeg"
    assert bb.image_filename == "bb-poster.jpeg"
    assert bb.categories == ["TV Series", "Drama", "Featured"]
    assert dragon.name == "How To Train Your Dragon"
    assert dragon.year is None and dragon.quality is None
    assert dragon.image_url is None  # traversal filename rejected
    assert dragon.image_filename is None


def test_search_posts_accepts_bare_list_payload():
    def handler(request):
        return httpx.Response(
            200,
            json=[{"id": 7, "name": "Listed", "type": "movie", "image": "x.jpg"}],
        )

    async def run():
        async with _mock_client(handler) as client:
            return await search_posts("ListShape", client=client)

    results = _run(run())
    assert [(r.post_id, r.name) for r in results] == [(7, "Listed")]


def test_search_posts_cache_hit_and_empty_cached():
    calls = []

    def handler(request):
        calls.append(str(request.url))
        if "searchTerm=zzzz" in str(request.url):
            return httpx.Response(200, json={"posts": []})
        return httpx.Response(
            200, json={"posts": [{"id": 1, "name": "Dark", "type": "series"}]}
        )

    async def run():
        async with _mock_client(handler) as client:
            first = await search_posts("Dark", client=client)
            second = await search_posts("  dark ", client=client)  # same key
            empty1 = await search_posts("zzzz", client=client)
            empty2 = await search_posts("zzzz", client=client)
            return first, second, empty1, empty2

    first, second, empty1, empty2 = _run(run())
    assert first == second and empty1 == empty2 == []
    assert len(calls) == 2  # one per distinct normalized query


def test_search_posts_errors_not_cached(monkeypatch):
    calls = {"n": 0}

    def handler(request):
        calls["n"] += 1
        if calls["n"] <= 2:  # first attempt: 500 twice (retry-once inside)
            return httpx.Response(500, text="boom")
        return httpx.Response(
            200, json={"posts": [{"id": 3, "name": "Recovered", "type": "series"}]}
        )

    async def fake_sleep(delay):
        pass

    monkeypatch.setattr(resolver, "_sleep", fake_sleep)

    async def run():
        async with _mock_client(handler) as client:
            with pytest.raises(PostsApiError):
                await search_posts("flaky", client=client)
            return await search_posts("flaky", client=client)

    results = _run(run())
    assert [r.name for r in results] == ["Recovered"]
    assert calls["n"] == 3  # 500, retry 500 (not cached), then success


def test_search_endpoint_short_query_400(client):
    for params in ({"q": "a"}, {"q": "  "}, {}):
        r = client.get("/api/sources/search", params=params)
        assert r.status_code == 400, r.text
        assert r.json() == {"detail": "Type at least 2 characters"}


def test_search_endpoint_ok_and_upstream_502(client, monkeypatch):
    async def fake_search(query, client=None):
        assert query == "Breaking Bad"
        return [
            PostSummary(
                post_id=89891,
                name="Breaking Bad",
                year="2008",
                quality="1080p",
                type="series",
                image_url="http://new.circleftp.net:5000/uploads/bb.jpg",
                image_filename="bb.jpg",
                categories=["TV Series"],
            )
        ]

    monkeypatch.setattr(sources_api, "search_posts", fake_search)
    r = client.get("/api/sources/search", params={"q": "Breaking Bad"})
    assert r.status_code == 200, r.text
    assert r.json() == {
        "results": [
            {
                "post_id": 89891,
                "name": "Breaking Bad",
                "year": "2008",
                "quality": "1080p",
                "type": "series",
                "image_url": "http://new.circleftp.net:5000/uploads/bb.jpg",
                "image_filename": "bb.jpg",
                "categories": ["TV Series"],
            }
        ]
    }

    async def boom(query, client=None):
        raise PostsApiError("search failed (HTTP 500)")

    monkeypatch.setattr(sources_api, "search_posts", boom)
    r = client.get("/api/sources/search", params={"q": "Breaking Bad"})
    assert r.status_code == 502, r.text
    assert "search failed" in r.json()["detail"]


# --------------------------------------------------------------- poster bytes


def test_fetch_poster_bytes_ok_and_rejections():
    calls = []

    def handler(request):
        calls.append(request.url.path)
        if request.url.path.endswith("good.jpg"):
            return httpx.Response(
                200, content=b"\xff\xd8poster", headers={"content-type": "image/jpeg"}
            )
        if request.url.path.endswith("text.jpg"):
            return httpx.Response(
                200, content=b"nope", headers={"content-type": "text/html"}
            )
        if request.url.path.endswith("big.jpg"):
            return httpx.Response(
                200,
                content=b"x" * 5_000_001,
                headers={"content-type": "image/jpeg"},
            )
        if request.url.path.endswith("noct.jpg"):
            return httpx.Response(200, content=b"rawbytes")
        return httpx.Response(404)

    async def run():
        async with _mock_client(handler) as client:
            good = await fetch_poster_bytes("good.jpg", client=client)
            text = await fetch_poster_bytes("text.jpg", client=client)
            big = await fetch_poster_bytes("big.jpg", client=client)
            noct = await fetch_poster_bytes("noct.jpg", client=client)
            missing = await fetch_poster_bytes("gone.jpg", client=client)
            return good, text, big, noct, missing

    good, text, big, noct, missing = _run(run())
    assert good == b"\xff\xd8poster"
    assert text is None and big is None and missing is None
    assert noct == b"rawbytes"  # empty content-type allowed

    calls.clear()

    async def run_traversal():
        async with _mock_client(handler) as client:
            assert await fetch_poster_bytes("../x.jpg", client=client) is None
            assert await fetch_poster_bytes("a/b.jpg", client=client) is None
            assert await fetch_poster_bytes("..\\x.jpg", client=client) is None
            assert await fetch_poster_bytes("", client=client) is None

    _run(run_traversal())
    assert calls == []  # traversal never reaches the transport


# ------------------------------------------------------------- politeness pack


def test_guarded_retry_once_on_500_then_success(monkeypatch):
    calls = []
    sleeps = []

    def handler(request):
        calls.append(request)
        if len(calls) == 1:
            return httpx.Response(500, text="boom")
        return httpx.Response(200, json={"ok": True})

    async def fake_sleep(delay):
        sleeps.append(delay)

    monkeypatch.setattr(resolver, "_sleep", fake_sleep)

    async def run():
        async with _mock_client(handler) as client:
            return await get_with_guarded_redirects(
                client, "http://new.circleftp.net:5000/api/index-links"
            )

    response = _run(run())
    assert response.status_code == 200
    assert len(calls) == 2
    assert sleeps == [2.0]
    assert all(c.headers["user-agent"] == resolver._HEADER_UA for c in calls)


def test_guarded_two_500s_and_no_retry_on_404(monkeypatch):
    sleeps = []

    async def fake_sleep(delay):
        sleeps.append(delay)

    monkeypatch.setattr(resolver, "_sleep", fake_sleep)
    calls = {"n": 0}

    def handler500(request):
        calls["n"] += 1
        return httpx.Response(500, text="boom")

    async def run(handler):
        async with _mock_client(handler) as client:
            return await get_with_guarded_redirects(
                client, "http://ftp6.circleftp.net/FILE/X/"
            )

    response = _run(run(handler500))
    assert response.status_code == 500
    assert calls["n"] == 2
    assert sleeps == [2.0]

    calls["n"] = 0
    sleeps.clear()

    def handler404(request):
        calls["n"] += 1
        return httpx.Response(404, text="gone")

    response = _run(run(handler404))
    assert response.status_code == 404
    assert calls["n"] == 1
    assert sleeps == []


def test_client_or_new_carries_ua_and_browse_listing_sends_ua():
    async def run():
        async with resolver._client_or_new(None) as client:
            assert client.headers["user-agent"] == resolver._HEADER_UA
        seen = {}

        def handler(request):
            seen["ua"] = request.headers.get("user-agent")
            return httpx.Response(
                200,
                text="<html><body><table><tr><td>"
                '<a href="a.mkv">a.mkv</a></td><td>1G</td></tr>'
                "</table></body></html>",
            )

        async with _mock_client(handler) as client:
            entries = await sources_api.fetch_folder_listing(
                "http://ftp6.circleftp.net/FILE/X/", client=client
            )
            return entries, seen["ua"]

    entries, ua = _run(run())
    assert entries[0].name == "a.mkv"
    assert ua == resolver._HEADER_UA


def test_index_tree_ttl_cache_and_fallback_not_cached(monkeypatch):
    now = [1000.0]
    monkeypatch.setattr(resolver, "_monotonic", lambda: now[0])
    calls = {"live": 0}

    def live_handler(request):
        calls["live"] += 1
        return httpx.Response(200, json=INDEX_PAYLOAD)

    async def run_live_twice():
        async with _mock_client(live_handler) as client:
            first = await fetch_index_tree(client=client)
            second = await fetch_index_tree(client=client)
            return first, second

    first, second = _run(run_live_twice())
    assert calls["live"] == 1  # second call served from the 3600s cache
    assert [g.name for g in first] == [g.name for g in second]

    now[0] += 3601  # expire

    async def run_live_once():
        async with _mock_client(live_handler) as client:
            return await fetch_index_tree(client=client)

    _run(run_live_once())
    assert calls["live"] == 2

    # Fallback (live failure) is NOT cached: next call retries live.
    resolver._clear_index_cache()

    def boom(request):
        raise httpx.ConnectError("offline", request=request)

    async def run_boom_then_live():
        async with _mock_client(boom) as client:
            fallback = await fetch_index_tree(client=client)
        before = calls["live"]
        async with _mock_client(live_handler) as client:
            live = await fetch_index_tree(client=client)
        return fallback, live, calls["live"] - before

    fallback, live, live_hits = _run(run_boom_then_live())
    urls = [r.url for g in fallback for r in g.roots]
    assert (
        "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/" in urls
    )
    assert live_hits == 1  # fallback was not cached; live fetched again
    assert any(g.name == "Movies" for g in live)


# --------------------------------------------------------- size enrichment


def _listing_html(rows) -> str:
    trs = "".join(
        f'<tr><td><a href="{quote(name)}">{name}</a></td><td>{size}</td></tr>'
        for name, size in rows
    )
    return f"<html><body><table>{trs}</table></body></html>"


def test_posts_fixture_resolve_enriches_sizes_from_folders():
    payload = json.loads((FIXTURES / "post_73467.json").read_text(encoding="utf-8"))
    # folder url -> [episode basenames]
    folder_eps: dict[str, list[str]] = {}
    for season in payload["content"]:
        for ep in season["episodes"]:
            parent = ep["link"].rsplit("/", 1)[0] + "/"
            folder_eps.setdefault(parent, []).append(
                unquote(ep["link"].rsplit("/", 1)[-1])
            )

    def handler(request):
        if request.url.path == "/api/posts/73467":
            return httpx.Response(200, json=payload)
        url = str(request.url)
        if url in folder_eps:
            rows = [(name, "1G") for name in folder_eps[url]]
            return httpx.Response(200, text=_listing_html(rows))
        return httpx.Response(404, text="gone")

    async def run():
        async with _mock_client(handler) as client:
            return await resolve_source_url(
                "http://new.circleftp.net/content/73467", client=client
            )

    folders = _run(run())
    assert len(folders) == 3
    assert [len(f.entries) for f in folders] == [10, 12, 10]
    for folder in folders:
        assert all(e.size_bytes == 1024**3 for e in folder.entries)


def test_posts_resolve_folder_404_keeps_sizes_none_and_succeeds():
    payload = {
        "id": 55,
        "type": "series",
        "content": [
            {
                "seasonName": "Season 1",
                "episodes": [
                    {
                        "link": "http://ftp9.circleftp.net/FILE/Breaking%20Bad/Season%201%201080p/Breaking.Bad.S01E01.1080p.mkv",
                        "title": "Ep1",
                    }
                ],
            }
        ],
    }

    def handler(request):
        if request.url.path == "/api/posts/55":
            return httpx.Response(200, json=payload)
        return httpx.Response(404, text="gone")

    async def run():
        async with _mock_client(handler) as client:
            return await resolve_source_url(
                "http://new.circleftp.net/content/55", client=client
            )

    folders = _run(run())
    assert len(folders) == 1
    assert folders[0].entries[0].size_bytes is None


def test_singlevideo_string_content_resolves_with_enrichment():
    file_url = (
        "http://ftp5.circleftp.net/FILE/Animation%20Dubbed%20Movies/"
        "How.To.Train.Your.Dragon.2010.1080p.mkv"
    )
    payload = {
        "id": 88283,
        "type": "singleVideo",
        "quality": "1080p",
        "image": "882f727c-b766-4a29-b774-8af0fe1c5b19.jpeg",
        "content": file_url,
    }
    folder_calls = []

    def handler(request):
        if request.url.path == "/api/posts/88283":
            return httpx.Response(200, json=payload)
        folder_calls.append(str(request.url))
        return httpx.Response(
            200,
            text=_listing_html([("How.To.Train.Your.Dragon.2010.1080p.mkv", "2.5G")]),
        )

    async def run():
        async with _mock_client(handler) as client:
            return await resolve_source_url(
                "http://new.circleftp.net/content/88283", client=client
            )

    folders = _run(run())
    assert len(folders) == 1
    assert folders[0].kind_guess == "movie"
    assert folders[0].entries[0].name == "How.To.Train.Your.Dragon.2010.1080p.mkv"
    assert folders[0].entries[0].size_bytes == int(round(2.5 * 1024**3))
    assert len(folder_calls) == 1


def test_posts_enrichment_caps_at_12_folders():
    episodes = []
    folder_to_name = {}
    for season in range(1, 14):
        folder = f"http://ftp9.circleftp.net/FILE/Show/Season%20{season}/"
        name = f"Show.S{season:02d}E01.1080p.mkv"
        folder_to_name[folder] = name
        episodes.append(
            {
                "seasonName": f"Season {season}",
                "episodes": [{"link": folder + name, "title": "E1"}],
            }
        )
    payload = {"id": 99, "type": "series", "content": episodes}
    folder_calls = []

    def handler(request):
        if request.url.path == "/api/posts/99":
            return httpx.Response(200, json=payload)
        url = str(request.url)
        folder_calls.append(url)
        name = folder_to_name.get(url)
        if name:
            return httpx.Response(200, text=_listing_html([(name, "1G")]))
        return httpx.Response(404)

    async def run():
        async with _mock_client(handler) as client:
            return await resolve_source_url(
                "http://new.circleftp.net/content/99", client=client
            )

    folders = _run(run())
    assert len(folders) == 13
    assert len(folder_calls) == 12  # cap: first 12 enriched, sequentially
    assert folders[0].entries[0].size_bytes == 1024**3
    assert folders[-1].entries[0].size_bytes is None  # 13th never fetched


# -------------------------------------------------------- poster fallback


def _make_title(client, source_url, poster_relpath=None):
    from app.db import get_session_factory
    from app.models import Title, TitleKind

    session = get_session_factory()()
    try:
        title = Title(
            kind=TitleKind.MOVIE,
            name="How To Train Your Dragon",
            year=2010,
            source_url=source_url,
            poster_relpath=poster_relpath,
        )
        session.add(title)
        session.commit()
        session.refresh(title)
        return title.id
    finally:
        session.close()


def _poster_handler(calls, detail_payload, image_bytes=b"\xff\xd8posterbytes"):
    def handler(request):
        calls.append(request.url.path)
        if request.url.path.startswith("/api/posts/"):
            return httpx.Response(200, json=detail_payload)
        if request.url.path.startswith("/uploads/"):
            return httpx.Response(
                200, content=image_bytes, headers={"content-type": "image/jpeg"}
            )
        return httpx.Response(404)

    return handler


def test_ensure_poster_downloads_sets_relpath(client, tmp_path):
    title_id = _make_title(client, "http://new.circleftp.net/content/88283")
    calls = []
    handler = _poster_handler(calls, {"image": "dragon.jpeg"})

    from app.db import get_session_factory

    async def run2():
        session = get_session_factory()()
        try:
            from app.models import Title

            title = session.get(Title, title_id)
            mock = _mock_client(handler)
            try:
                result = await ensure_circleftp_poster(
                    session, title, client=mock, posters_dir=tmp_path / "posters"
                )
            finally:
                await mock.aclose()
            return result, title.poster_relpath
        finally:
            session.close()

    result, relpath = _run(run2())
    assert result == "data/posters/circleftp-88283.jpg"
    assert relpath == "data/posters/circleftp-88283.jpg"
    written = tmp_path / "posters" / "circleftp-88283.jpg"
    assert written.read_bytes() == b"\xff\xd8posterbytes"
    assert calls == ["/api/posts/88283", "/uploads/dragon.jpeg"]


def test_ensure_poster_no_image_and_traversal_skip(client, tmp_path):
    from app.db import get_session_factory
    from app.models import Title

    async def attempt(title_id, handler):
        session = get_session_factory()()
        try:
            title = session.get(Title, title_id)
            mock = _mock_client(handler)
            try:
                result = await ensure_circleftp_poster(
                    session, title, client=mock, posters_dir=tmp_path / "p"
                )
            finally:
                await mock.aclose()
            return result, title.poster_relpath
        finally:
            session.close()

    # Detail without image -> None, no uploads fetch.
    tid = _make_title(client, "http://new.circleftp.net/content/88283")
    calls: list[str] = []
    result, relpath = _run(attempt(tid, _poster_handler(calls, {"image": None})))
    assert result is None and relpath is None
    assert calls == ["/api/posts/88283"]

    # Traversal image -> skipped, no uploads fetch.
    tid2 = _make_title(client, "http://new.circleftp.net/content/88283")
    calls.clear()
    result, relpath = _run(attempt(tid2, _poster_handler(calls, {"image": "../x.jpg"})))
    assert result is None and relpath is None
    assert calls == ["/api/posts/88283"]

    # Poster already set -> no fetch at all.
    tid3 = _make_title(
        client,
        "http://new.circleftp.net/content/88283",
        poster_relpath="data/posters/existing.jpg",
    )
    calls.clear()
    result, relpath = _run(attempt(tid3, _poster_handler(calls, {"image": "d.jpg"})))
    assert result is None and relpath == "data/posters/existing.jpg"
    assert calls == []


# ----------------------------------------------------------- duplicate guard


def _breaking_bad_folders():
    folders = []
    for season in (1, 2):
        base_url = (
            "http://ftp9.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"
            f"Breaking%20Bad%20(TV%20Series%202008-2013)/Season%20{season}%201080p/"
        )
        name = f"Breaking.Bad.S{season:02d}E01.1080p.mkv"
        folders.append(
            SourceFolder(
                base_url=base_url,
                host="ftp9.circleftp.net",
                kind_guess="tv",
                entries=[DirEntry(name=name, url=base_url + name, is_dir=False)],
            )
        )
    return folders


def test_resolve_preview_flags_possible_duplicate(client, monkeypatch):
    from app.db import get_session_factory
    from app.models import Title, TitleKind

    session = get_session_factory()()
    try:
        existing = Title(kind=TitleKind.TV, name="Breaking Bad", year=2008)
        session.add(existing)
        session.commit()
        existing_id = existing.id
    finally:
        session.close()

    async def fake_resolve(url, client=None):
        return _breaking_bad_folders()

    monkeypatch.setattr(sources_api, "resolve_source_url", fake_resolve)
    r = client.post(
        "/api/sources/resolve", json={"url": "http://new.circleftp.net/content/89891"}
    )
    assert r.status_code == 200, r.text
    assert r.json()["possible_duplicate"] == {
        "title_id": existing_id,
        "name": "Breaking Bad",
    }


def test_resolve_preview_no_duplicate_on_name_or_year_mismatch(client, monkeypatch):
    from app.db import get_session_factory
    from app.models import Title, TitleKind

    session = get_session_factory()()
    try:
        session.add(Title(kind=TitleKind.TV, name="Breaking Bad", year=1999))
        session.add(Title(kind=TitleKind.TV, name="Something Else", year=2008))
        session.commit()
    finally:
        session.close()

    async def fake_resolve(url, client=None):
        return _breaking_bad_folders()

    monkeypatch.setattr(sources_api, "resolve_source_url", fake_resolve)
    r = client.post(
        "/api/sources/resolve", json={"url": "http://new.circleftp.net/content/89891"}
    )
    assert r.status_code == 200, r.text
    assert r.json()["possible_duplicate"] is None


def test_add_trailing_slash_variant_returns_existing_200(client, monkeypatch):
    from app.api import library as library_api

    base_url = "http://ftp5.circleftp.net/FILE/English%20Movies/"

    def factory():
        name = "Some.Movie.2020.1080p.mkv"
        return [
            SourceFolder(
                base_url=base_url,
                host="ftp5.circleftp.net",
                kind_guess="movie",
                entries=[
                    DirEntry(
                        name=name,
                        url=base_url + name,
                        size_bytes=2_500_000_000,
                        is_dir=False,
                    )
                ],
            )
        ]

    async def fake_resolve(url, client=None):
        return factory()

    monkeypatch.setattr(library_api, "resolve_source_url", fake_resolve)
    first = client.post("/api/titles", json={"source_url": base_url.rstrip("/")})
    assert first.status_code == 201, first.text
    second = client.post("/api/titles", json={"source_url": base_url})
    assert second.status_code == 200, second.text
    assert second.json()["id"] == first.json()["id"]
    assert len(client.get("/api/titles").json()) == 1


# ---------------------------------------------- add/match poster integration


def _movie_folders():
    base_url = "http://ftp5.circleftp.net/FILE/English%20Movies/"
    name = "Some.Movie.2020.1080p.mkv"
    return [
        SourceFolder(
            base_url=base_url,
            host="ftp5.circleftp.net",
            kind_guess="movie",
            entries=[
                DirEntry(
                    name=name,
                    url=base_url + name,
                    size_bytes=2_500_000_000,
                    is_dir=False,
                )
            ],
        )
    ]


def test_add_title_content_source_gets_poster_fallback(client, monkeypatch, tmp_path):
    from app.api import library as library_api

    async def fake_resolve(url, client=None):
        return _movie_folders()

    monkeypatch.setattr(library_api, "resolve_source_url", fake_resolve)
    from app.config import Settings

    _posters_target = tmp_path / "posters"
    monkeypatch.setattr(
        Settings, "posters_dir", property(lambda self, p=_posters_target: p)
    )
    counts = {"detail": 0, "bytes": 0}

    async def fake_detail(post_id, client=None):
        counts["detail"] += 1
        assert str(post_id) == "88283"
        return {"image": "dragon.jpeg"}

    async def fake_bytes(image, client=None):
        counts["bytes"] += 1
        assert image == "dragon.jpeg"
        return b"\xff\xd8added"

    monkeypatch.setattr(posts_module, "fetch_post_detail", fake_detail)
    monkeypatch.setattr(posts_module, "fetch_poster_bytes", fake_bytes)

    r = client.post(
        "/api/titles",
        json={"source_url": "http://new.circleftp.net/content/88283"},
    )
    assert r.status_code == 201, r.text
    assert r.json()["poster_relpath"] == "data/posters/circleftp-88283.jpg"
    assert (
        tmp_path / "posters" / "circleftp-88283.jpg"
    ).read_bytes() == b"\xff\xd8added"
    assert counts == {"detail": 1, "bytes": 1}


def test_add_title_candidate_poster_skips_fallback_fetch(client, monkeypatch, tmp_path):
    from app.api import library as library_api

    async def fake_resolve(url, client=None):
        return _movie_folders()

    monkeypatch.setattr(library_api, "resolve_source_url", fake_resolve)
    counts = {"detail": 0}

    async def fake_detail(post_id, client=None):
        counts["detail"] += 1
        return {"image": "dragon.jpeg"}

    async def fake_bytes(image, client=None):  # pragma: no cover
        raise AssertionError("fallback must not fetch when poster already set")

    monkeypatch.setattr(posts_module, "fetch_post_detail", fake_detail)
    monkeypatch.setattr(posts_module, "fetch_poster_bytes", fake_bytes)

    async def fake_apply_metadata(session, title, candidate):
        title.poster_relpath = "data/posters/tmdb-42.jpg"
        session.add(title)
        session.commit()
        return title

    monkeypatch.setattr(library_api, "apply_metadata", fake_apply_metadata)
    r = client.post(
        "/api/titles",
        json={
            "source_url": "http://new.circleftp.net/content/88283",
            "metadata_candidate": {
                "external_source": "tmdb",
                "external_id": 42,
                "name": "Some Movie",
                "year": 2020,
                "poster_url": None,
                "overview": None,
                "backdrop_url": None,
            },
        },
    )
    assert r.status_code == 201, r.text
    assert r.json()["poster_relpath"] == "data/posters/tmdb-42.jpg"
    assert counts["detail"] == 0  # no extra fetch at all


def test_match_title_poster_fallback_when_candidate_has_none(
    client, monkeypatch, tmp_path
):
    from app.api import library as library_api

    async def fake_resolve(url, client=None):
        return _movie_folders()

    monkeypatch.setattr(library_api, "resolve_source_url", fake_resolve)
    added = client.post(
        "/api/titles",
        json={"source_url": "http://ftp5.circleftp.net/FILE/English%20Movies/"},
    )
    assert added.status_code == 201, added.text
    title_id = added.json()["id"]
    assert added.json()["poster_relpath"] is None

    # Pretend this title came from a content/<id> post.
    from app.db import get_session_factory
    from app.models import Title

    session = get_session_factory()()
    try:
        title = session.get(Title, title_id)
        title.source_url = "http://new.circleftp.net/content/88283"
        session.commit()
    finally:
        session.close()

    from app.config import Settings

    _posters_target = tmp_path / "posters"
    monkeypatch.setattr(
        Settings, "posters_dir", property(lambda self, p=_posters_target: p)
    )

    async def fake_detail(post_id, client=None):
        return {"image": "dragon.jpeg"}

    async def fake_bytes(image, client=None):
        return b"\xff\xd8matched"

    monkeypatch.setattr(posts_module, "fetch_post_detail", fake_detail)
    monkeypatch.setattr(posts_module, "fetch_poster_bytes", fake_bytes)

    r = client.post(
        f"/api/titles/{title_id}/match",
        json={
            "candidate": {
                "external_source": "tmdb",
                "external_id": 42,
                "name": "Some Movie",
                "year": 2020,
                "poster_url": None,
                "overview": "Match overview.",
                "backdrop_url": None,
            }
        },
    )
    assert r.status_code == 200, r.text
    assert r.json()["poster_relpath"] == "data/posters/circleftp-88283.jpg"
    assert (
        tmp_path / "posters" / "circleftp-88283.jpg"
    ).read_bytes() == b"\xff\xd8matched"


# ------------------------------------------------------- thumb proxy endpoint


def test_thumb_endpoint_serves_bytes_type_and_cache_control(client, monkeypatch):
    async def fake_bytes(image, client=None):
        assert image == "bb-poster.png"
        return b"\x89PNG-thumb"

    monkeypatch.setattr(sources_api, "fetch_poster_bytes", fake_bytes)
    r = client.get("/api/sources/thumb", params={"file": "bb-poster.png"})
    assert r.status_code == 200, r.text
    assert r.content == b"\x89PNG-thumb"
    assert r.headers["content-type"] == "image/png"
    assert r.headers["cache-control"] == "public, max-age=86400"

    async def fake_jpeg(image, client=None):
        return b"\xff\xd8jpeg"

    monkeypatch.setattr(sources_api, "fetch_poster_bytes", fake_jpeg)
    r = client.get("/api/sources/thumb", params={"file": "bb-poster.jpeg"})
    assert r.status_code == 200, r.text
    assert r.headers["content-type"].startswith("image/jpeg")


def test_thumb_endpoint_rejects_traversal_without_fetch(client, monkeypatch):
    calls = []

    async def fake_bytes(image, client=None):
        calls.append(image)
        return b"should-not-fetch"

    monkeypatch.setattr(sources_api, "fetch_poster_bytes", fake_bytes)
    for url in (
        "/api/sources/thumb?file=../x.jpg",
        "/api/sources/thumb?file=a/b.jpg",
        "/api/sources/thumb?file=%2e%2e%2fx.jpg",
        "/api/sources/thumb?file=..%2fx.jpg",
        "/api/sources/thumb?file=",
    ):
        r = client.get(url)
        assert r.status_code == 400, (url, r.text)
    assert calls == []


def test_thumb_endpoint_404_when_upstream_missing(client, monkeypatch):
    async def fake_none(image, client=None):
        return None

    monkeypatch.setattr(sources_api, "fetch_poster_bytes", fake_none)
    r = client.get("/api/sources/thumb", params={"file": "gone.jpg"})
    assert r.status_code == 404, r.text


def test_thumb_endpoint_404_for_non_image_and_oversized_via_real_fetch(
    client, monkeypatch
):
    real_fetch = posts_module.fetch_poster_bytes

    def wrap(handler):
        async def fake_bytes(image, client=None):
            async with _mock_client(handler) as mock:
                return await real_fetch(image, client=mock)

        return fake_bytes

    monkeypatch.setattr(
        sources_api,
        "fetch_poster_bytes",
        wrap(
            lambda req: httpx.Response(
                200, content=b"<html>nope</html>", headers={"content-type": "text/html"}
            )
        ),
    )
    r = client.get("/api/sources/thumb", params={"file": "page.jpg"})
    assert r.status_code == 404, r.text

    monkeypatch.setattr(
        sources_api,
        "fetch_poster_bytes",
        wrap(
            lambda req: httpx.Response(
                200,
                content=b"x" * 5_000_001,
                headers={"content-type": "image/jpeg"},
            )
        ),
    )
    r = client.get("/api/sources/thumb", params={"file": "big.jpg"})
    assert r.status_code == 404, r.text

    # And through the same real fetch path a valid image still serves.
    monkeypatch.setattr(
        sources_api,
        "fetch_poster_bytes",
        wrap(
            lambda req: httpx.Response(
                200, content=b"\xff\xd8ok", headers={"content-type": "image/jpeg"}
            )
        ),
    )
    r = client.get("/api/sources/thumb", params={"file": "ok.jpg"})
    assert r.status_code == 200, r.text
    assert r.content == b"\xff\xd8ok"


# ------------------------------------------------- thumb proxy disk cache (D4)


def test_thumb_cache_second_request_skips_upstream(client, monkeypatch, tmp_path):
    """Second request for the same file is served from data/thumb-cache."""
    cache_dir = tmp_path / "thumb-cache"
    monkeypatch.setattr(sources_api, "THUMB_CACHE_DIR", cache_dir)
    real_fetch = posts_module.fetch_poster_bytes
    upstream_calls = []

    def handler(request):
        upstream_calls.append(str(request.url))
        return httpx.Response(
            200, content=b"\xff\xd8cached-thumb", headers={"content-type": "image/jpeg"}
        )

    async def fake_bytes(image, client=None):
        async with _mock_client(handler) as mock:
            return await real_fetch(image, client=mock)

    monkeypatch.setattr(sources_api, "fetch_poster_bytes", fake_bytes)

    first = client.get("/api/sources/thumb", params={"file": "cache-alpha.jpg"})
    assert first.status_code == 200, first.text
    assert first.content == b"\xff\xd8cached-thumb"
    assert first.headers["cache-control"] == "public, max-age=86400"
    assert len(upstream_calls) == 1
    assert (cache_dir / "cache-alpha.jpg").read_bytes() == b"\xff\xd8cached-thumb"

    second = client.get("/api/sources/thumb", params={"file": "cache-alpha.jpg"})
    assert second.status_code == 200, second.text
    assert second.content == b"\xff\xd8cached-thumb"
    assert len(upstream_calls) == 1

    third = client.get("/api/sources/thumb", params={"file": "cache-beta.jpg"})
    assert third.status_code == 200, third.text
    assert len(upstream_calls) == 2
    assert (cache_dir / "cache-beta.jpg").is_file()


def test_thumb_cache_traversal_still_400_without_fetch(client, monkeypatch, tmp_path):
    """Traversal validation runs before (and instead of) any cache lookup."""
    cache_dir = tmp_path / "thumb-cache"
    cache_dir.mkdir(parents=True)
    monkeypatch.setattr(sources_api, "THUMB_CACHE_DIR", cache_dir)
    calls = []

    async def fake_bytes(image, client=None):
        calls.append(image)
        return b"should-not-fetch"

    monkeypatch.setattr(sources_api, "fetch_poster_bytes", fake_bytes)
    for url in (
        "/api/sources/thumb?file=../cache-alpha.jpg",
        "/api/sources/thumb?file=a/b.jpg",
        "/api/sources/thumb?file=%2e%2e%2fcache-alpha.jpg",
        "/api/sources/thumb?file=..%2fcache-alpha.jpg",
        "/api/sources/thumb?file=",
    ):
        r = client.get(url)
        assert r.status_code == 400, (url, r.text)
    assert calls == []
    assert list(cache_dir.iterdir()) == []
