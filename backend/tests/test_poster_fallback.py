"""Poster fallback via CircleFTP posts name-search.

All offline: ``search_posts`` / ``fetch_poster_bytes`` /
``fetch_post_detail`` are monkeypatched fakes; posters land in tmp dirs.
"""

from app.db import get_session_factory
from app.models import Episode, Title, TitleKind
from app.scraper import posts as posts_module
from app.scraper.posts import PostSummary


def _seed_title(
    kind=TitleKind.MOVIE,
    name="How to Train Your Dragon",
    year=2010,
    poster_relpath=None,
    source_url="http://ftp5.circleftp.net/FILE/Movies/",
):
    session = get_session_factory()()
    try:
        title = Title(
            kind=kind,
            name=name,
            year=year,
            poster_relpath=poster_relpath,
            source_url=source_url,
        )
        session.add(title)
        session.flush()
        session.add(
            Episode(
                title_id=title.id,
                season_number=1,
                number=1,
                name="movie-file" if kind == TitleKind.MOVIE else "ep1",
                filename="movie.mkv",
            )
        )
        session.commit()
        return title.id
    finally:
        session.close()


def _patch_fallback(
    client, monkeypatch, tmp_path, *, results, poster_bytes=b"\xff\xd8poster"
):
    """Patch posts-module collaborators; return call-recording lists."""
    calls = {"search": [], "bytes": [], "detail": []}

    async def fake_search(query, client=None, **kwargs):
        calls["search"].append(query)
        return results

    async def fake_bytes(image_filename, client=None, **kwargs):
        calls["bytes"].append(image_filename)
        return poster_bytes

    async def fake_detail(post_id, client=None, **kwargs):
        calls["detail"].append(post_id)
        return {"image": "detail-poster.jpg"}

    monkeypatch.setattr(posts_module, "search_posts", fake_search)
    monkeypatch.setattr(posts_module, "fetch_poster_bytes", fake_bytes)
    monkeypatch.setattr(posts_module, "fetch_post_detail", fake_detail)
    from app.config import Settings

    posters_target = tmp_path / "posters"
    monkeypatch.setattr(
        Settings, "posters_dir", property(lambda self, p=posters_target: p)
    )
    return calls


def test_exact_movie_match_sets_file_and_relpath(client, monkeypatch, tmp_path):
    title_id = _seed_title()
    summary = PostSummary(
        post_id=42,
        name="How to Train Your Dragon",
        year="2010",
        type="singleVideo",
        image_url="http://new.circleftp.net:5000/uploads/dragon.jpg",
        image_filename="dragon.jpg",
    )
    calls = _patch_fallback(client, monkeypatch, tmp_path, results=[summary])

    r = client.post(f"/api/titles/{title_id}/poster-fallback")
    assert r.status_code == 200, r.text
    assert r.json() == {
        "poster_relpath": "data/posters/circleftp-42.jpg",
        "source_post_id": 42,
    }
    assert calls["search"] == ["How to Train Your Dragon 2010"]
    assert calls["bytes"] == ["dragon.jpg"]
    assert (tmp_path / "posters" / "circleftp-42.jpg").read_bytes() == b"\xff\xd8poster"

    session = get_session_factory()()
    try:
        assert (
            session.get(Title, title_id).poster_relpath
            == "data/posters/circleftp-42.jpg"
        )
    finally:
        session.close()


def test_wrong_type_and_wrong_year_skipped_first_exact_wins(
    client, monkeypatch, tmp_path
):
    title_id = _seed_title()
    results = [
        PostSummary(
            post_id=1,
            name="How to Train Your Dragon",
            year="2010",
            type="series",
            image_filename="series.jpg",
            image_url="http://new.circleftp.net:5000/uploads/series.jpg",
        ),
        PostSummary(
            post_id=2,
            name="How to Train Your Dragon",
            year="2011-01-01",
            type="singleVideo",
            image_filename="wrong-year.jpg",
            image_url="http://new.circleftp.net:5000/uploads/wrong-year.jpg",
        ),
        PostSummary(
            post_id=3,
            name="how to train your dragon!",
            year="2010-06-15",
            type="multiFile",
            image_filename="right.jpg",
            image_url="http://new.circleftp.net:5000/uploads/right.jpg",
        ),
    ]
    calls = _patch_fallback(client, monkeypatch, tmp_path, results=results)

    r = client.post(f"/api/titles/{title_id}/poster-fallback")
    assert r.status_code == 200, r.text
    assert r.json()["source_post_id"] == 3
    assert calls["bytes"] == ["right.jpg"]


def test_tv_title_accepts_series_via_endpoint(client, monkeypatch, tmp_path):
    title_id = _seed_title(kind=TitleKind.TV, name="Breaking Bad", year=2008)
    results = [
        PostSummary(
            post_id=7,
            name="Breaking Bad",
            year="2008-2013",
            type="series",
            image_filename="bb.jpg",
            image_url="http://new.circleftp.net:5000/uploads/bb.jpg",
        ),
    ]
    _patch_fallback(client, monkeypatch, tmp_path, results=results)

    r = client.post(f"/api/titles/{title_id}/poster-fallback")
    assert r.status_code == 200, r.text
    assert r.json() == {
        "poster_relpath": "data/posters/circleftp-7.jpg",
        "source_post_id": 7,
    }


def test_no_match_returns_nulls_and_writes_no_file(client, monkeypatch, tmp_path):
    title_id = _seed_title()
    results = [
        PostSummary(
            post_id=9,
            name="Something Else",
            year="2010",
            type="singleVideo",
            image_filename="x.jpg",
            image_url="http://new.circleftp.net:5000/uploads/x.jpg",
        ),
    ]
    calls = _patch_fallback(client, monkeypatch, tmp_path, results=results)

    r = client.post(f"/api/titles/{title_id}/poster-fallback")
    assert r.status_code == 200, r.text
    assert r.json() == {"poster_relpath": None, "source_post_id": None}
    assert calls["bytes"] == []
    assert not (tmp_path / "posters" / "circleftp-9.jpg").exists()

    session = get_session_factory()()
    try:
        assert session.get(Title, title_id).poster_relpath is None
    finally:
        session.close()


def test_existing_poster_returns_it_with_zero_upstream_calls(
    client, monkeypatch, tmp_path
):
    title_id = _seed_title(poster_relpath="data/posters/existing.jpg")
    calls = _patch_fallback(client, monkeypatch, tmp_path, results=[])

    r = client.post(f"/api/titles/{title_id}/poster-fallback")
    assert r.status_code == 200, r.text
    assert r.json() == {
        "poster_relpath": "data/posters/existing.jpg",
        "source_post_id": None,
    }
    assert calls["search"] == []
    assert calls["bytes"] == []
    assert calls["detail"] == []


def test_unknown_title_404(client):
    r = client.post("/api/titles/999999/poster-fallback")
    assert r.status_code == 404


def test_traversal_image_filename_rejected(client, monkeypatch, tmp_path):
    title_id = _seed_title()
    results = [
        PostSummary(
            post_id=55,
            name="How to Train Your Dragon",
            year="2010",
            type="singleVideo",
            image_filename="../evil.jpg",
            image_url="http://new.circleftp.net:5000/uploads/../evil.jpg",
        )
    ]
    calls = _patch_fallback(client, monkeypatch, tmp_path, results=results)

    async def evil_detail(post_id, client=None, **kwargs):
        calls["detail"].append(post_id)
        return {"image": "../evil.jpg"}

    monkeypatch.setattr(posts_module, "fetch_post_detail", evil_detail)

    r = client.post(f"/api/titles/{title_id}/poster-fallback")
    assert r.status_code == 200, r.text
    assert r.json() == {"poster_relpath": None, "source_post_id": None}
    assert calls["bytes"] == []
    assert not (tmp_path / "posters" / "circleftp-55.jpg").exists()


def test_missing_image_url_uses_post_detail(client, monkeypatch, tmp_path):
    title_id = _seed_title()
    results = [
        PostSummary(
            post_id=66,
            name="How to Train Your Dragon",
            year="2010",
            type="singleVideo",
            image_url=None,
            image_filename=None,
        ),
    ]
    calls = _patch_fallback(client, monkeypatch, tmp_path, results=results)

    r = client.post(f"/api/titles/{title_id}/poster-fallback")
    assert r.status_code == 200, r.text
    assert r.json() == {
        "poster_relpath": "data/posters/circleftp-66.jpg",
        "source_post_id": 66,
    }
    assert calls["detail"] == [66]
    assert calls["bytes"] == ["detail-poster.jpg"]


# ---------------------------------------------------------------- add / match


def _movie_folders():
    from app.scraper.listing import DirEntry
    from app.scraper.resolver import SourceFolder

    base_url = "http://ftp5.circleftp.net/FILE/English%20Movies/"
    name = "Some.Movie.2020.1080p.WEB-DL.mkv"
    return [
        SourceFolder(
            base_url=base_url,
            host="ftp5.circleftp.net",
            kind_guess="movie",
            entries=[
                DirEntry(name=name, url=base_url + name, size_bytes=10, is_dir=False)
            ],
        )
    ]


def _tv_folders():
    from app.scraper.listing import DirEntry
    from app.scraper.resolver import SourceFolder

    base_url = "http://ftp6.circleftp.net/FILE/TV/Some.Show.S01/"
    name = "some.show.s01e01.1080p.mkv"
    return [
        SourceFolder(
            base_url=base_url,
            host="ftp6.circleftp.net",
            kind_guess="tv",
            entries=[
                DirEntry(name=name, url=base_url + name, size_bytes=10, is_dir=False)
            ],
        )
    ]


def _patch_resolve(monkeypatch, factory):
    async def fake_resolve(url, client=None):
        return factory()

    monkeypatch.setattr("app.api.library.resolve_source_url", fake_resolve)


def _patch_fallback_finder(monkeypatch, *, set_poster=True):
    from app.api import library as library_api

    calls = []

    async def fake_finder(session, title, posters_dir=None, client=None, **kwargs):
        calls.append((title.name, str(getattr(title.kind, "value", title.kind))))
        if set_poster:
            title.poster_relpath = "data/posters/circleftp-99.jpg"
            session.add(title)
            session.commit()
            return title.poster_relpath, 99
        return None, None

    monkeypatch.setattr(library_api, "ensure_poster_from_posts_search", fake_finder)
    return calls


def test_add_title_movie_auto_tries_poster_fallback(client, monkeypatch):
    _patch_resolve(monkeypatch, _movie_folders)
    calls = _patch_fallback_finder(monkeypatch)
    payload = {
        "source_url": "http://ftp5.circleftp.net/FILE/English%20Movies/",
        "metadata_candidate": {
            "external_source": "tmdb",
            "external_id": 42,
            "name": "Some Movie",
            "year": 2020,
            "poster_url": None,
            "overview": "A movie.",
            "backdrop_url": None,
            "genres": ["Drama"],
            "rating": 7.5,
        },
    }
    r = client.post("/api/titles", json=payload)
    assert r.status_code == 201, r.text
    body = r.json()
    assert body["poster_relpath"] == "data/posters/circleftp-99.jpg"
    assert calls == [("Some Movie", "movie")]


def test_add_title_tv_does_not_auto_search(client, monkeypatch):
    _patch_resolve(monkeypatch, _tv_folders)
    calls = _patch_fallback_finder(monkeypatch)

    async def fake_episodes(show_id, client=None, **kwargs):
        return []

    monkeypatch.setattr("app.api.library.tvmaze_episodes", fake_episodes)
    payload = {
        "source_url": "http://ftp6.circleftp.net/FILE/TV/Some.Show.S01/",
        "metadata_candidate": {
            "external_source": "tvmaze",
            "external_id": 1871,
            "name": "Some Show",
            "year": 2020,
            "poster_url": None,
            "overview": "A show.",
            "backdrop_url": None,
            "genres": ["Drama"],
            "rating": 8.0,
        },
    }
    r = client.post("/api/titles", json=payload)
    assert r.status_code == 201, r.text
    assert r.json()["poster_relpath"] is None
    assert calls == []


def test_match_title_tries_fallback_for_tv_too(client, monkeypatch):
    title_id = _seed_title(kind=TitleKind.TV, name="Old Name", year=2008)
    calls = _patch_fallback_finder(monkeypatch)

    async def fake_episodes(show_id, client=None, **kwargs):
        return []

    monkeypatch.setattr("app.api.library.tvmaze_episodes", fake_episodes)
    payload = {
        "candidate": {
            "external_source": "tvmaze",
            "external_id": 1871,
            "name": "Breaking Bad",
            "year": 2008,
            "poster_url": None,
            "overview": "Crime saga.",
            "backdrop_url": None,
            "genres": ["Drama"],
            "rating": 9.5,
        }
    }
    r = client.post(f"/api/titles/{title_id}/match", json=payload)
    assert r.status_code == 200, r.text
    assert r.json()["poster_relpath"] == "data/posters/circleftp-99.jpg"
    assert calls == [("Breaking Bad", "tv")]
