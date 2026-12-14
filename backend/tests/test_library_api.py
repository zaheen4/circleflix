def test_health_and_defaults(client):
    r = client.get("/api/health")
    assert r.status_code == 200
    assert r.json() == {"status": "ok", "port": 18765}
    from app.config import Settings

    assert Settings().port == 18765
    from pathlib import Path

    assert Path(Settings().library_path).parts[-2:] == ("Videos", "CircleLibrary")


def test_bind_address_resolves_env_file_port(tmp_path, monkeypatch):
    monkeypatch.delenv("CIRCLEFLIX_PORT", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_LAN", raising=False)
    env_file = tmp_path / ".env"
    env_file.write_text("CIRCLEFLIX_PORT=9999\n")
    from app.config import Settings, resolved_bind_address

    settings = Settings(_env_file=str(env_file))
    assert settings.port == 9999
    assert resolved_bind_address(settings) == ("127.0.0.1", 9999)


def test_run_sh_bind_resolver_reads_project_env_file():
    # Exact resolver command run.sh uses (`python -m app.config`); the
    # project .env is the only source (shell CIRCLEFLIX_PORT stripped), so
    # a .env-only port can never diverge from the bound port.
    import os
    import subprocess
    import sys

    from app.config import PROJECT_ROOT

    env_path = PROJECT_ROOT / ".env"
    original = env_path.read_bytes() if env_path.exists() else None
    env = {
        k: v
        for k, v in os.environ.items()
        if k not in {"CIRCLEFLIX_PORT", "CIRCLEFLIX_LAN"}
    }
    env["PYTHONPATH"] = str(PROJECT_ROOT / "backend")
    try:
        env_path.write_text("CIRCLEFLIX_PORT=9999\n")
        result = subprocess.run(
            [sys.executable, "-m", "app.config"],
            cwd=PROJECT_ROOT,
            env=env,
            capture_output=True,
            text=True,
            timeout=30,
        )
        assert result.returncode == 0, result.stderr
        assert result.stdout.strip() == "127.0.0.1 9999"
    finally:
        if original is None:
            env_path.unlink(missing_ok=True)
        else:
            env_path.write_bytes(original)


def test_env_file_lan_resolves_wildcard_host(tmp_path, monkeypatch):
    monkeypatch.delenv("CIRCLEFLIX_PORT", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_LAN", raising=False)
    env_file = tmp_path / ".env"
    env_file.write_text("CIRCLEFLIX_LAN=1\n")
    from app.config import Settings, resolved_bind_address

    settings = Settings(_env_file=str(env_file))
    assert settings.lan is True
    assert resolved_bind_address(settings) == ("0.0.0.0", 18765)


def test_lan_startup_warning_for_env_lan(tmp_path, monkeypatch, caplog):
    import logging

    monkeypatch.setenv("CIRCLEFLIX_LAN", "1")
    from fastapi.testclient import TestClient

    from app.config import Settings
    from app.db import reset_engine
    from app.main import create_app

    settings = Settings(db_path=tmp_path / "lan.db")
    assert settings.lan is True
    app = create_app(settings)
    try:
        with caplog.at_level(logging.WARNING, logger="app.main"):
            with TestClient(app):
                pass
    finally:
        reset_engine()
    assert "LAN" in caplog.text
    assert "0.0.0.0" in caplog.text


# --------------------------------------------------------------------------
# library + watch-state API (add-by-URL, preview, candidates, home)
# All network collaborators are monkeypatched fakes; no live calls.
# --------------------------------------------------------------------------

from app.metadata.matcher import (
    EpisodeMeta,
    MetadataCandidate,
    MetadataUnavailable,
)
from app.scraper.listing import DirEntry
from app.scraper.resolver import SourceFolder, UnresolvableSourceError

MR_ROBOT_SOURCE_URL = (
    "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"
    "Mr.%20Robot%20(TV%20Series%202015-2019)/"
)
# Real Mr. Robot episode counts: S1 10, S2 12, S3 10, S4 13 = 45 files.
SEASON_COUNTS = {1: 10, 2: 12, 3: 10, 4: 13}


def _file_size(season: int, episode: int) -> int:
    return 1_500_000_000 + season * 10_000_000 + episode * 1_000_000


def _mr_robot_folders(*, sizes=True, extra_unmatched=False, extra_720p=False):
    """Leaf season folders S01-S04 mimicking the ftp6 tree after resolving."""
    folders = []
    for season, count in SEASON_COUNTS.items():
        base_url = (
            MR_ROBOT_SOURCE_URL
            + f"Mr.Robot.S{season:02d}.1080p.BluRay.x264-ROVERS%5brartv%5d/"
        )
        entries = []
        for ep in range(1, count + 1):
            name = f"mr.robot.s{season:02d}e{ep:02d}.1080p.bluray.x264-rovers.mkv"
            entries.append(
                DirEntry(
                    name=name,
                    url=base_url + name,
                    size_bytes=_file_size(season, ep) if sizes else None,
                    is_dir=False,
                )
            )
        if extra_720p and season == 1:
            name = "mr.robot.s01e01.720p.webrip.x264.mkv"
            entries.append(
                DirEntry(
                    name=name,
                    url=base_url + name,
                    size_bytes=800_000_000,
                    is_dir=False,
                )
            )
        if extra_unmatched and season == 2:
            name = "mr.robot.s02.trailer.1080p.mkv"
            entries.append(
                DirEntry(
                    name=name,
                    url=base_url + name,
                    size_bytes=123_000_000 if sizes else None,
                    is_dir=False,
                )
            )
        folders.append(
            SourceFolder(
                base_url=base_url,
                host="ftp6.circleftp.net",
                kind_guess="tv",
                entries=entries,
            )
        )
    return folders


def _movie_folders():
    base_url = "http://ftp5.circleftp.net/FILE/English%20Movies/"
    name = "Some.Movie.2020.1080p.WEB-DL.x264.mkv"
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


def _patch_resolve(monkeypatch, factory=_mr_robot_folders):
    async def fake_resolve(url, client=None):
        return factory()

    monkeypatch.setattr("app.api.sources.resolve_source_url", fake_resolve)
    monkeypatch.setattr("app.api.library.resolve_source_url", fake_resolve)
    return fake_resolve


def _patch_no_find_candidates(monkeypatch):
    async def explode(*args, **kwargs):
        raise AssertionError("add must not call find_candidates")

    monkeypatch.setattr("app.api.library.find_candidates", explode)


def _tvmaze_candidate(**overrides):
    payload = {
        "external_source": "tvmaze",
        "external_id": 1871,
        "name": "Mr. Robot",
        "year": 2015,
        "poster_url": None,
        "overview": "Elliot, a cyber-security engineer by day.",
        "backdrop_url": None,
    }
    payload.update(overrides)
    return payload


def _add_mr_robot(client, **extra):
    payload = {"source_url": MR_ROBOT_SOURCE_URL, "quality": "1080p"}
    payload.update(extra)
    return client.post("/api/titles", json=payload)


def _episode(detail, season, number):
    for ep in detail["episodes"]:
        if ep["season_number"] == season and ep["number"] == number:
            return ep
    raise AssertionError(f"episode S{season}E{number} not in detail")


def _patch_tvmaze_episodes(monkeypatch, metas):
    async def fake_episodes(show_id, client=None, **kwargs):
        assert show_id == 1871, show_id
        return metas

    monkeypatch.setattr("app.api.library.tvmaze_episodes", fake_episodes)


# --------------------------------------------------------------------- preview


def test_resolve_preview_mr_robot_counts_totals_and_qualities(client, monkeypatch):
    _patch_resolve(monkeypatch)
    r = client.post("/api/sources/resolve", json={"url": MR_ROBOT_SOURCE_URL})
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["kind_guess"] == "tv"
    assert body["episode_count"] == 45
    assert [f["season_number"] for f in body["folders"]] == [1, 2, 3, 4]
    assert [len(f["episodes"]) for f in body["folders"]] == [10, 12, 10, 13]
    expected_total = sum(e.size_bytes for f in _mr_robot_folders() for e in f.entries)
    assert body["total_bytes"] == expected_total
    assert body["qualities"] == [
        {"quality": "1080p", "episode_count": 45, "total_bytes": expected_total}
    ]
    assert body["unmatched_filenames"] == []
    first = body["folders"][0]["episodes"][0]
    assert first["filename"] == "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv"
    assert (first["season_number"], first["number"]) == (1, 1)
    assert first["matched"] is True


def test_resolve_preview_unknown_sizes_null_and_unmatched_listed(client, monkeypatch):
    _patch_resolve(
        monkeypatch,
        lambda: _mr_robot_folders(sizes=False, extra_unmatched=True),
    )
    r = client.post("/api/sources/resolve", json={"url": MR_ROBOT_SOURCE_URL})
    assert r.status_code == 200, r.text
    body = r.json()
    # Posts-API honesty: unknown sizes stay null, never fabricated 0.
    assert body["total_bytes"] is None
    assert all(f["total_bytes"] is None for f in body["folders"])
    assert body["qualities"][0]["total_bytes"] is None
    assert body["episode_count"] == 46
    assert body["unmatched_filenames"] == ["mr.robot.s02.trailer.1080p.mkv"]
    s02 = body["folders"][1]
    assert s02["unmatched_filenames"] == ["mr.robot.s02.trailer.1080p.mkv"]
    trailer = [e for e in s02["episodes"] if not e["matched"]]
    assert len(trailer) == 1
    assert trailer[0]["season_number"] == 2
    assert trailer[0]["number"] is None
    assert trailer[0]["size_bytes"] is None


def test_resolve_unresolvable_returns_422_with_guidance(client, monkeypatch):
    async def fake_resolve(url, client=None):
        raise UnresolvableSourceError("No entries found. Paste a folder URL.")

    monkeypatch.setattr("app.api.sources.resolve_source_url", fake_resolve)
    monkeypatch.setattr("app.api.library.resolve_source_url", fake_resolve)
    r = client.post("/api/sources/resolve", json={"url": "http://example.com/x/"})
    assert r.status_code == 422, r.text
    assert "folder" in r.json()["detail"].lower()


# ----------------------------------------------------------------------- add


def test_add_by_url_creates_one_title_four_seasons_45_episodes(client, monkeypatch):
    _patch_resolve(monkeypatch)
    _patch_no_find_candidates(monkeypatch)  # no auto-match on ambiguous metadata
    r = _add_mr_robot(client)
    assert r.status_code == 201, r.text
    body = r.json()
    assert body["kind"] == "tv"
    assert body["name"] == "Mr. Robot"
    assert body["year"] == 2015
    assert body["source_url"] == MR_ROBOT_SOURCE_URL
    assert body["tvmaze_id"] is None and body["tmdb_id"] is None
    assert [s["number"] for s in body["seasons"]] == [1, 2, 3, 4]
    assert len(body["episodes"]) == 45
    first = _episode(body, 1, 1)
    assert first["filename"] == "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv"
    assert first["size_bytes"] == _file_size(1, 1)
    assert first["quality"] == "1080p"
    assert first["host"] == "ftp6.circleftp.net"
    assert first["status"] == "available"
    last = _episode(body, 4, 13)
    assert last["filename"] == "mr.robot.s04e13.1080p.bluray.x264-rovers.mkv"

    # Detail endpoint agrees; list is lightweight and filterable.
    detail = client.get(f"/api/titles/{body['id']}")
    assert detail.status_code == 200
    assert len(detail.json()["episodes"]) == 45
    assert len(client.get("/api/titles?kind=tv").json()) == 1
    assert client.get("/api/titles?kind=movie").json() == []
    hits = client.get("/api/titles?q=robot").json()
    assert [t["id"] for t in hits] == [body["id"]]
    assert client.get("/api/titles?q=nomatch").json() == []
    assert client.get("/api/titles/9999").status_code == 404


def test_add_duplicate_source_url_returns_existing_200(client, monkeypatch):
    _patch_resolve(monkeypatch)
    first = _add_mr_robot(client)
    assert first.status_code == 201
    second = _add_mr_robot(client)
    assert second.status_code == 200, second.text
    assert second.json()["id"] == first.json()["id"]
    assert len(second.json()["episodes"]) == 45
    assert len(client.get("/api/titles").json()) == 1


def test_add_duplicate_external_id_returns_existing_200(client, monkeypatch):
    _patch_resolve(monkeypatch)
    _patch_tvmaze_episodes(monkeypatch, [])
    first = _add_mr_robot(client, metadata_candidate=_tvmaze_candidate())
    assert first.status_code == 201, first.text
    assert first.json()["tvmaze_id"] == 1871
    second = client.post(
        "/api/titles",
        json={
            "source_url": MR_ROBOT_SOURCE_URL + "mirror/",
            "quality": "1080p",
            "metadata_candidate": _tvmaze_candidate(),
        },
    )
    assert second.status_code == 200, second.text
    assert second.json()["id"] == first.json()["id"]
    assert len(client.get("/api/titles").json()) == 1


def test_add_with_tvmaze_candidate_enriches_episodes(client, monkeypatch):
    _patch_resolve(monkeypatch)
    _patch_tvmaze_episodes(
        monkeypatch,
        [
            EpisodeMeta(1, 1, "eps1.0_hellofriend.mov", "2015-06-24"),
            EpisodeMeta(1, 2, "eps1.1_ones-and-zeroes.mpeg", "2015-07-01"),
            EpisodeMeta(4, 13, "eps4.9_hello.flac", "2019-12-22"),
        ],
    )
    r = _add_mr_robot(client, metadata_candidate=_tvmaze_candidate())
    assert r.status_code == 201, r.text
    body = r.json()
    assert body["tvmaze_id"] == 1871
    assert body["synopsis"] == "Elliot, a cyber-security engineer by day."
    assert body["poster_relpath"] is None  # candidate carried no poster_url
    e11 = _episode(body, 1, 1)
    assert e11["name"] == "eps1.0_hellofriend.mov"
    assert e11["airdate"] == "2015-06-24"
    assert _episode(body, 4, 13)["name"] == "eps4.9_hello.flac"
    # Unenriched episodes keep their filename-derived (stem) name.
    e13 = _episode(body, 1, 3)
    assert e13["name"] == "mr.robot.s01e03.1080p.bluray.x264-rovers"
    assert e13["airdate"] is None


def test_enrichment_failure_is_non_fatal(client, monkeypatch):
    _patch_resolve(monkeypatch)

    async def boom(show_id, client=None, **kwargs):
        raise MetadataUnavailable("TVmaze down")

    monkeypatch.setattr("app.api.library.tvmaze_episodes", boom)
    r = _add_mr_robot(client, metadata_candidate=_tvmaze_candidate())
    assert r.status_code == 201, r.text
    e11 = _episode(r.json(), 1, 1)
    assert e11["name"] == "mr.robot.s01e01.1080p.bluray.x264-rovers"
    assert e11["airdate"] is None


def test_add_unmatched_file_status_and_null_number(client, monkeypatch):
    _patch_resolve(monkeypatch, lambda: _mr_robot_folders(extra_unmatched=True))
    r = _add_mr_robot(client)
    assert r.status_code == 201, r.text
    body = r.json()
    assert len(body["episodes"]) == 46
    unmatched = [e for e in body["episodes"] if e["status"] == "unmatched"]
    assert len(unmatched) == 1
    assert unmatched[0]["filename"] == "mr.robot.s02.trailer.1080p.mkv"
    assert unmatched[0]["season_number"] == 2  # folder-derived
    assert unmatched[0]["number"] is None


def test_add_quality_filter_ignores_other_qualities(client, monkeypatch):
    _patch_resolve(monkeypatch, lambda: _mr_robot_folders(extra_720p=True))
    r = _add_mr_robot(client)  # quality="1080p" only
    assert r.status_code == 201, r.text
    body = r.json()
    assert len(body["episodes"]) == 45
    assert {e["quality"] for e in body["episodes"]} == {"1080p"}


def test_add_movie_single_file(client, monkeypatch):
    _patch_resolve(monkeypatch, _movie_folders)
    r = client.post(
        "/api/titles",
        json={
            "source_url": "http://ftp5.circleftp.net/FILE/English%20Movies/",
            "quality": "1080p",
        },
    )
    assert r.status_code == 201, r.text
    body = r.json()
    assert body["kind"] == "movie"
    assert body["name"] == "Some Movie"
    assert body["year"] == 2020
    assert [s["number"] for s in body["seasons"]] == [1]
    assert len(body["episodes"]) == 1
    ep = body["episodes"][0]
    assert (ep["season_number"], ep["number"]) == (1, 1)
    assert ep["status"] == "available"
    assert ep["filename"] == "Some.Movie.2020.1080p.WEB-DL.x264.mkv"


def test_candidate_validation_rejects_evil_external_source(client, monkeypatch):
    _patch_resolve(monkeypatch)
    evil = _tvmaze_candidate(external_source="../../evil")
    r = client.post("/api/titles/{}/match".format(1), json={"candidate": evil})
    assert r.status_code == 422, r.text
    r = client.post(
        "/api/titles",
        json={
            "source_url": MR_ROBOT_SOURCE_URL,
            "quality": "1080p",
            "metadata_candidate": evil,
        },
    )
    assert r.status_code == 422, r.text
    assert client.get("/api/titles").json() == []  # nothing created


# ------------------------------------------------------------------ candidates


def test_candidates_passes_kind_explicitly_and_roundtrips_backdrop(client, monkeypatch):
    _patch_resolve(monkeypatch)
    added = _add_mr_robot(client)
    assert added.status_code == 201
    title_id = added.json()["id"]
    seen = {}

    async def fake_find(name, year=None, kind="tv", **kwargs):
        seen.update(name=name, year=year, kind=kind, kwargs=kwargs)
        return [
            MetadataCandidate(
                "tvmaze",
                1871,
                "Mr. Robot",
                2015,
                "https://img/poster.jpg",
                "Elliot story.",
                None,
            ),
            MetadataCandidate(
                "tmdb",
                76331,
                "Mr. Robot",
                2015,
                "https://img/p2.jpg",
                "Overview.",
                "https://img/backdrop.jpg",
            ),
        ]

    monkeypatch.setattr("app.api.library.find_candidates", fake_find)
    r = client.get(f"/api/titles/{title_id}/candidates")
    assert r.status_code == 200, r.text
    assert seen["kind"] == "tv"
    assert (seen["name"], seen["year"]) == ("Mr. Robot", 2015)
    body = r.json()
    assert [c["external_source"] for c in body] == ["tvmaze", "tmdb"]
    assert body[1]["backdrop_url"] == "https://img/backdrop.jpg"
    assert body[0]["backdrop_url"] is None
    assert client.get("/api/titles/9999/candidates").status_code == 404


def test_candidates_movie_kind_is_explicit(client, monkeypatch):
    _patch_resolve(monkeypatch, _movie_folders)
    added = client.post(
        "/api/titles",
        json={
            "source_url": "http://ftp5.circleftp.net/FILE/English%20Movies/",
            "quality": "1080p",
        },
    )
    assert added.status_code == 201, added.text
    seen = {}

    async def fake_find(name, year=None, kind="tv", **kwargs):
        seen["kind"] = kind
        return []

    monkeypatch.setattr("app.api.library.find_candidates", fake_find)
    r = client.get(f"/api/titles/{added.json()['id']}/candidates")
    assert r.status_code == 200 and r.json() == []
    assert seen["kind"] == "movie"


def test_candidates_unavailable_maps_to_503(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]

    async def fake_find(name, year=None, kind="tv", **kwargs):
        raise MetadataUnavailable("TVmaze rate limited")

    monkeypatch.setattr("app.api.library.find_candidates", fake_find)
    r = client.get(f"/api/titles/{title_id}/candidates")
    assert r.status_code == 503, r.text
    assert "TVmaze rate limited" in r.json()["detail"]


def test_match_applies_metadata_and_enriches(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]
    assert (
        _episode(client.get(f"/api/titles/{title_id}").json(), 1, 1)["name"]
        == "mr.robot.s01e01.1080p.bluray.x264-rovers"
    )
    _patch_tvmaze_episodes(
        monkeypatch,
        [
            EpisodeMeta(1, 1, "eps1.0_hellofriend.mov", "2015-06-24"),
        ],
    )
    r = client.post(
        f"/api/titles/{title_id}/match",
        json={"candidate": _tvmaze_candidate()},
    )
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["tvmaze_id"] == 1871
    assert body["name"] == "Mr. Robot"
    assert body["synopsis"] == "Elliot, a cyber-security engineer by day."
    e11 = _episode(body, 1, 1)
    assert e11["name"] == "eps1.0_hellofriend.mov"
    assert e11["airdate"] == "2015-06-24"
    assert (
        client.post(
            "/api/titles/9999/match", json={"candidate": _tvmaze_candidate()}
        ).status_code
        == 404
    )


# ---------------------------------------------------------------- watch state


def test_watched_toggle_and_progress(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]
    detail = client.get(f"/api/titles/{title_id}").json()
    ep_id = _episode(detail, 1, 1)["id"]

    r = client.post(f"/api/episodes/{ep_id}/progress", json={"progress_seconds": 1200})
    assert r.status_code == 200, r.text
    assert r.json()["progress_seconds"] == 1200
    assert r.json()["status"] == "available"
    assert r.json()["watched_at"] is None

    # Watched is watched_at only; status stays "available"
    # (previously asserted status=="watched" here).
    r = client.post(f"/api/episodes/{ep_id}/watched", json={"watched": True})
    assert r.status_code == 200, r.text
    assert r.json()["status"] == "available"
    assert r.json()["watched_at"] is not None

    # Unwatch clears watched_at only: status and progress untouched
    # (previously asserted progress_seconds reset to 0 here).
    r = client.post(f"/api/episodes/{ep_id}/watched", json={"watched": False})
    assert r.status_code == 200, r.text
    assert r.json()["status"] == "available"
    assert r.json()["watched_at"] is None
    assert r.json()["progress_seconds"] == 1200

    assert (
        client.post("/api/episodes/9999/watched", json={"watched": True}).status_code
        == 404
    )
    assert (
        client.post(
            "/api/episodes/9999/progress", json={"progress_seconds": 5}
        ).status_code
        == 404
    )
    assert (
        client.post(
            f"/api/episodes/{ep_id}/progress", json={"progress_seconds": -1}
        ).status_code
        == 422
    )


def test_home_continue_watching_and_recently_added(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]

    home = client.get("/api/home").json()
    assert home["continue_watching"] == []  # not started yet
    assert [t["id"] for t in home["recently_added"]] == [title_id]

    detail = client.get(f"/api/titles/{title_id}").json()
    e11, e12 = _episode(detail, 1, 1)["id"], _episode(detail, 1, 2)["id"]
    client.post(f"/api/episodes/{e11}/watched", json={"watched": True})
    client.post(f"/api/episodes/{e12}/progress", json={"progress_seconds": 600})

    home = client.get("/api/home").json()
    assert len(home["continue_watching"]) == 1
    item = home["continue_watching"][0]
    assert item["title"]["id"] == title_id
    assert item["episode"]["id"] == e12
    assert item["episode"]["progress_seconds"] == 600
    assert [t["id"] for t in home["recently_added"]] == [title_id]

    # Everything watched -> finished title drops out of continue-watching.
    for ep in client.get(f"/api/titles/{title_id}").json()["episodes"]:
        client.post(f"/api/episodes/{ep['id']}/watched", json={"watched": True})
    assert client.get("/api/home").json()["continue_watching"] == []


def test_patch_episode_manual_remap(client, monkeypatch):
    _patch_resolve(monkeypatch, lambda: _mr_robot_folders(extra_unmatched=True))
    title_id = _add_mr_robot(client).json()["id"]
    detail = client.get(f"/api/titles/{title_id}").json()
    bad = [e for e in detail["episodes"] if e["status"] == "unmatched"][0]
    assert bad["status"] == "unmatched" and bad["number"] is None

    r = client.patch(
        f"/api/episodes/{bad['id']}", json={"season_number": 2, "number": 99}
    )
    assert r.status_code == 200, r.text
    assert r.json()["season_number"] == 2
    assert r.json()["number"] == 99
    assert r.json()["status"] == "available"
    assert (
        client.patch(
            "/api/episodes/9999", json={"season_number": 1, "number": 1}
        ).status_code
        == 404
    )
    # Remapping into a season with no row yet creates the Season row.
    r = client.patch(
        f"/api/episodes/{bad['id']}", json={"season_number": 9, "number": 1}
    )
    assert r.status_code == 200, r.text
    detail = client.get(f"/api/titles/{title_id}").json()
    assert [s["number"] for s in detail["seasons"]] == [1, 2, 3, 4, 9]


def test_collection_root_preview_lists_subfolders_and_add_422(client, monkeypatch):
    def factory():
        return [
            SourceFolder(
                base_url=MR_ROBOT_SOURCE_URL,
                host="ftp6.circleftp.net",
                kind_guess="tv",
                entries=[
                    DirEntry(
                        name=f"Mr.Robot.S0{n}.1080p.BluRay/",
                        url=MR_ROBOT_SOURCE_URL + f"Mr.Robot.S0{n}/",
                        is_dir=True,
                    )
                    for n in (1, 2, 3, 4)
                ],
            )
        ]

    _patch_resolve(monkeypatch, factory)
    r = client.post("/api/sources/resolve", json={"url": MR_ROBOT_SOURCE_URL})
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["episode_count"] == 0
    assert body["total_bytes"] is None
    assert len(body["folders"][0]["subfolders"]) == 4
    r = _add_mr_robot(client)
    assert r.status_code == 422, r.text
    assert "folder" in r.json()["detail"].lower()


def test_match_tmdb_candidate_skips_tvmaze_enrichment(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]

    async def explode(show_id, client=None, **kwargs):
        raise AssertionError("TMDB-only match must not fetch TVmaze episodes")

    monkeypatch.setattr("app.api.library.tvmaze_episodes", explode)
    r = client.post(
        f"/api/titles/{title_id}/match",
        json={
            "candidate": {
                "external_source": "tmdb",
                "external_id": 76331,
                "name": "Mr. Robot",
                "year": 2015,
                "poster_url": None,
                "overview": "TMDB overview.",
                "backdrop_url": None,
            }
        },
    )
    assert r.status_code == 200, r.text
    assert r.json()["tmdb_id"] == 76331
    assert r.json()["tvmaze_id"] is None
    assert r.json()["synopsis"] == "TMDB overview."


# --------------------------------------- home started-check and add-title quality dedupe


def test_home_continue_watching_includes_downloaded_title(client, monkeypatch):
    """Downloaded (not watched, no progress) counts as started."""
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]
    detail = client.get(f"/api/titles/{title_id}").json()
    e11 = _episode(detail, 1, 1)
    assert client.get("/api/home").json()["continue_watching"] == []

    # Set status directly in the DB (download completion happens
    # elsewhere; here we only pin the home-feed started-check).
    from app.db import get_session_factory
    from app.models import Episode

    session = get_session_factory()()
    try:
        ep = session.get(Episode, e11["id"])
        ep.status = "downloaded"
        session.commit()
    finally:
        session.close()

    home = client.get("/api/home").json()
    assert len(home["continue_watching"]) == 1
    item = home["continue_watching"][0]
    assert item["title"]["id"] == title_id
    assert item["episode"]["id"] == e11["id"]
    assert item["episode"]["status"] == "downloaded"
    assert item["episode"]["progress_seconds"] == 0


def test_add_quality_omitted_dedupes_keeping_largest_and_filter_first(
    client, monkeypatch
):
    """No quality -> one row per (season, number), largest wins.

    None size counts as smallest; equal sizes keep the first encountered.
    With quality="720p" the filter applies first and only the 720p row
    is imported.
    """
    base_url = MR_ROBOT_SOURCE_URL + "Mr.Robot.S01.1080p.BluRay.x264-ROVERS%5brartv%5d/"

    def entry(name, size):
        return DirEntry(name=name, url=base_url + name, size_bytes=size, is_dir=False)

    def factory():
        return [
            SourceFolder(
                base_url=base_url,
                host="ftp6.circleftp.net",
                kind_guess="tv",
                entries=[
                    entry("mr.robot.s01e01.720p.webrip.x264.mkv", 800_000_000),
                    entry(
                        "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv", 1_510_000_000
                    ),
                    entry("mr.robot.s01e01.1080p.bluray.x264-alt.mkv", 1_510_000_000),
                    entry("mr.robot.s01e02.1080p.bluray.x264-rovers.mkv", None),
                    entry("mr.robot.s01e02.1080p.bluray.x264-alt.mkv", 1_520_000_000),
                ],
            )
        ]

    _patch_resolve(monkeypatch, factory)

    # Quality omitted entirely.
    r = client.post("/api/titles", json={"source_url": MR_ROBOT_SOURCE_URL})
    assert r.status_code == 201, r.text
    body = r.json()
    assert len(body["episodes"]) == 2
    e01_rows = [
        e for e in body["episodes"] if e["season_number"] == 1 and e["number"] == 1
    ]
    assert len(e01_rows) == 1
    # Largest wins over the earlier-encountered 720p; tie at 1.51G keeps
    # the first encountered (…-rovers, not …-alt).
    assert e01_rows[0]["quality"] == "1080p"
    assert e01_rows[0]["filename"] == "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv"
    assert e01_rows[0]["size_bytes"] == 1_510_000_000
    e02_rows = [
        e for e in body["episodes"] if e["season_number"] == 1 and e["number"] == 2
    ]
    assert len(e02_rows) == 1
    # None size is smallest: the sized …-alt file beats the earlier None.
    assert e02_rows[0]["filename"] == "mr.robot.s01e02.1080p.bluray.x264-alt.mkv"
    assert e02_rows[0]["size_bytes"] == 1_520_000_000

    # Quality filter applies first: only the 720p row is imported.
    r = client.post(
        "/api/titles",
        json={"source_url": MR_ROBOT_SOURCE_URL + "mirror/", "quality": "720p"},
    )
    assert r.status_code == 201, r.text
    body = r.json()
    assert len(body["episodes"]) == 1
    assert body["episodes"][0]["quality"] == "720p"
    assert body["episodes"][0]["size_bytes"] == 800_000_000
    assert body["episodes"][0]["filename"].startswith("mr.robot.s01e01.720p")


def test_add_two_quality_season_folders_dedupes_and_filters(client, monkeypatch):
    """Two Season 1 folders (720p + 1080p) reach add-title.
    Quality omitted -> dedupe keeps the largest (1080p) rows; quality=720p
    -> only the 720p rows import."""
    low_url = MR_ROBOT_SOURCE_URL + "Season%201%20720p/"
    high_url = MR_ROBOT_SOURCE_URL + "Season%201%201080p/"

    def entry(base, name, size):
        return DirEntry(name=name, url=base + name, size_bytes=size, is_dir=False)

    def factory():
        return [
            SourceFolder(
                base_url=low_url,
                host="ftp6.circleftp.net",
                kind_guess="tv",
                entries=[
                    entry(low_url, "mr.robot.s01e01.720p.webrip.mkv", 800_000_000),
                    entry(low_url, "mr.robot.s01e02.720p.webrip.mkv", 810_000_000),
                ],
            ),
            SourceFolder(
                base_url=high_url,
                host="ftp6.circleftp.net",
                kind_guess="tv",
                entries=[
                    entry(high_url, "mr.robot.s01e01.1080p.bluray.mkv", 1_510_000_000),
                    entry(high_url, "mr.robot.s01e02.1080p.bluray.mkv", 1_520_000_000),
                ],
            ),
        ]

    _patch_resolve(monkeypatch, factory)

    r = client.post("/api/titles", json={"source_url": MR_ROBOT_SOURCE_URL})
    assert r.status_code == 201, r.text
    body = r.json()
    assert len(body["episodes"]) == 2
    assert {e["quality"] for e in body["episodes"]} == {"1080p"}
    assert {e["size_bytes"] for e in body["episodes"]} == {1_510_000_000, 1_520_000_000}

    r = client.post(
        "/api/titles",
        json={"source_url": MR_ROBOT_SOURCE_URL + "mirror/", "quality": "720p"},
    )
    assert r.status_code == 201, r.text
    body = r.json()
    assert len(body["episodes"]) == 2
    assert {e["quality"] for e in body["episodes"]} == {"720p"}
    assert {e["size_bytes"] for e in body["episodes"]} == {800_000_000, 810_000_000}


# ------------------------------------------- watched toggle preserves episode status
# Watched-ness is watched_at only; the status enum must never be overwritten
# by the watched toggle (downloaded+watched is the common state).


def _set_episode_status(episode_id, status):
    from app.db import get_session_factory
    from app.models import Episode

    session = get_session_factory()()
    try:
        ep = session.get(Episode, episode_id)
        ep.status = status
        session.commit()
    finally:
        session.close()


def test_watched_toggle_preserves_downloaded_status(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]
    detail = client.get(f"/api/titles/{title_id}").json()
    ep_id = _episode(detail, 1, 1)["id"]
    _set_episode_status(ep_id, "downloaded")

    r = client.post(f"/api/episodes/{ep_id}/watched", json={"watched": True})
    assert r.status_code == 200, r.text
    assert r.json()["status"] == "downloaded"
    assert r.json()["watched_at"] is not None

    r = client.post(f"/api/episodes/{ep_id}/watched", json={"watched": False})
    assert r.status_code == 200, r.text
    assert r.json()["status"] == "downloaded"
    assert r.json()["watched_at"] is None


def test_watched_toggle_preserves_available_status_and_progress(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]
    detail = client.get(f"/api/titles/{title_id}").json()
    ep_id = _episode(detail, 1, 1)["id"]
    assert _episode(detail, 1, 1)["status"] == "available"

    client.post(f"/api/episodes/{ep_id}/progress", json={"progress_seconds": 1200})
    r = client.post(f"/api/episodes/{ep_id}/watched", json={"watched": True})
    assert r.status_code == 200, r.text
    assert r.json()["status"] == "available"
    assert r.json()["watched_at"] is not None

    # Unwatch clears watched_at only: status (and progress) untouched.
    r = client.post(f"/api/episodes/{ep_id}/watched", json={"watched": False})
    assert r.status_code == 200, r.text
    assert r.json()["status"] == "available"
    assert r.json()["watched_at"] is None
    assert r.json()["progress_seconds"] == 1200


def test_home_next_episode_skips_downloaded_and_watched(client, monkeypatch):
    _patch_resolve(monkeypatch)
    title_id = _add_mr_robot(client).json()["id"]
    detail = client.get(f"/api/titles/{title_id}").json()
    e11 = _episode(detail, 1, 1)["id"]
    e12 = _episode(detail, 1, 2)["id"]
    _set_episode_status(e11, "downloaded")
    _set_episode_status(e12, "downloaded")

    # E01 downloaded + watched: watched-ness is watched_at, status survives.
    r = client.post(f"/api/episodes/{e11}/watched", json={"watched": True})
    assert r.json()["status"] == "downloaded"
    assert r.json()["watched_at"] is not None

    home = client.get("/api/home").json()
    assert len(home["continue_watching"]) == 1
    item = home["continue_watching"][0]
    assert item["title"]["id"] == title_id
    assert item["episode"]["id"] == e12
    assert item["episode"]["status"] == "downloaded"
    assert item["episode"]["watched_at"] is None

    # Fully watched_at title drops out of continue-watching.
    for ep in client.get(f"/api/titles/{title_id}").json()["episodes"]:
        client.post(f"/api/episodes/{ep['id']}/watched", json={"watched": True})
    assert client.get("/api/home").json()["continue_watching"] == []
