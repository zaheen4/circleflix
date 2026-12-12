"""Task 7 backend additions: poster serving, episode-open, SPA deep links."""

from fastapi.testclient import TestClient

from app.config import Settings
from app.db import get_session, get_session_factory, init_db, reset_engine
from app.main import create_app


def _make_client(tmp_path, monkeypatch, *, posters_dir=None, dist_dir=None, lan=False):
    if posters_dir is not None:
        monkeypatch.setattr(
            Settings, "posters_dir", property(lambda self, p=posters_dir: p)
        )
    if dist_dir is not None:
        monkeypatch.setattr("app.main.FRONTEND_DIST", dist_dir)
    settings = Settings(
        db_path=tmp_path / "task7.db",
        library_path=tmp_path / "library",
        lan=lan,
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
    return app, settings


def _seed_episode(tmp_path, *, with_file=True, with_job=True, dest_name="s01e01.mkv"):
    from app.downloads.worker import dest_path_for
    from app.models import (
        DownloadJob,
        DownloadJobStatus,
        Episode,
        EpisodeStatus,
        Title,
        TitleKind,
    )

    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name="Mr. Robot", year=2015)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=1,
            name="eps1.0",
            filename=dest_name,
            file_url=f"http://ftp6.example/{dest_name}",
            size_bytes=1234,
            quality="1080p",
            status=EpisodeStatus.DOWNLOADED,
        )
        session.add(episode)
        session.commit()
        session.refresh(episode)
        session.refresh(title)
        derived = dest_path_for(tmp_path / "library", title, episode)
        job = None
        if with_job:
            job = DownloadJob(
                episode_id=episode.id,
                title_id=title.id,
                url=episode.file_url,
                dest_path=str(derived),
                status=DownloadJobStatus.COMPLETE,
            )
            session.add(job)
            session.commit()
        if with_file:
            derived.parent.mkdir(parents=True, exist_ok=True)
            derived.write_bytes(b"fake-mkv")
        return episode.id, derived
    finally:
        session.close()


# --------------------------------------------------------------------- posters


def test_poster_served_and_missing_404(tmp_path, monkeypatch):
    posters = tmp_path / "posters"
    posters.mkdir(parents=True)
    (posters / "tvmaze-1871.jpg").write_bytes(b"poster-bytes")
    app, _settings = _make_client(tmp_path, monkeypatch, posters_dir=posters)
    try:
        with TestClient(app) as client:
            ok = client.get("/posters/tvmaze-1871.jpg")
            assert ok.status_code == 200, ok.text
            assert ok.content == b"poster-bytes"
            missing = client.get("/posters/tvmaze-9999.jpg")
            assert missing.status_code == 404
    finally:
        reset_engine()


def test_posters_dir_created_when_missing(tmp_path, monkeypatch):
    posters = tmp_path / "new-posters"
    assert not posters.exists()
    app, _settings = _make_client(tmp_path, monkeypatch, posters_dir=posters)
    try:
        assert posters.is_dir()
        with TestClient(app) as client:
            assert client.get("/posters/nope.jpg").status_code == 404
    finally:
        reset_engine()


# ---------------------------------------------------------------- episode open


def test_open_happy_path_uses_latest_complete_job(tmp_path, monkeypatch):
    app, _settings = _make_client(tmp_path, monkeypatch)
    episode_id, derived = _seed_episode(tmp_path)
    calls = []

    def fake_popen(argv, *args, **kwargs):
        calls.append((argv, args, kwargs))
        return object()

    monkeypatch.setattr("subprocess.Popen", fake_popen)
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/open")
            assert r.status_code == 200, r.text
            assert r.json() == {"opened": True, "path": str(derived)}
            assert len(calls) == 1
            argv, _args, kwargs = calls[0]
            assert argv == ["xdg-open", str(derived)]
            assert kwargs.get("shell") is not True
    finally:
        reset_engine()


def test_open_derives_path_when_no_complete_job(tmp_path, monkeypatch):
    app, _settings = _make_client(tmp_path, monkeypatch)
    episode_id, derived = _seed_episode(tmp_path, with_job=False)
    calls = []
    monkeypatch.setattr(
        "subprocess.Popen", lambda argv, *a, **k: calls.append(argv) or object()
    )
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/open")
            assert r.status_code == 200, r.text
            assert calls == [["xdg-open", str(derived)]]
    finally:
        reset_engine()


def test_open_missing_file_404_and_no_launch(tmp_path, monkeypatch):
    app, _settings = _make_client(tmp_path, monkeypatch)
    episode_id, _derived = _seed_episode(tmp_path, with_file=False)
    calls = []
    monkeypatch.setattr(
        "subprocess.Popen", lambda argv, *a, **k: calls.append(argv) or object()
    )
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/open")
            assert r.status_code == 404, r.text
            assert calls == []
            assert client.post("/api/episodes/9999/open").status_code == 404
    finally:
        reset_engine()


def test_open_disabled_in_lan_mode(tmp_path, monkeypatch):
    app, settings = _make_client(tmp_path, monkeypatch)
    episode_id, _derived = _seed_episode(tmp_path)
    calls = []
    monkeypatch.setattr(
        "subprocess.Popen", lambda argv, *a, **k: calls.append(argv) or object()
    )
    monkeypatch.setattr(settings, "lan", True)
    try:
        with TestClient(app) as client:
            r = client.post(f"/api/episodes/{episode_id}/open")
            assert r.status_code == 403, r.text
            assert r.json()["detail"] == (
                "Open is disabled in LAN mode — open the file from the host machine"
            )
            assert calls == []
    finally:
        reset_engine()


# ------------------------------------------------------------------- SPA links


def test_spa_deep_link_serves_index_and_api_404_stays_404(tmp_path, monkeypatch):
    dist = tmp_path / "dist"
    (dist / "assets").mkdir(parents=True)
    (dist / "index.html").write_text(
        "<!doctype html><html><body><div id=\"root\"></div></body></html>",
        encoding="utf-8",
    )
    (dist / "assets" / "app.js").write_text("console.log(1)", encoding="utf-8")
    app, _settings = _make_client(tmp_path, monkeypatch, dist_dir=dist)
    try:
        with TestClient(app) as client:
            deep = client.get("/title/1")
            assert deep.status_code == 200, deep.text
            assert "text/html" in deep.headers["content-type"]
            assert 'id="root"' in deep.text
            assert client.get("/").status_code == 200
            asset = client.get("/assets/app.js")
            assert asset.status_code == 200
            assert "console.log" in asset.text
            api_missing = client.get("/api/does-not-exist")
            assert api_missing.status_code == 404
            poster_missing = client.get("/posters/missing.jpg")
            assert poster_missing.status_code == 404
    finally:
        reset_engine()
