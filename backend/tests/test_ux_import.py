from pathlib import Path

import pytest

from app.api import imports as imports_api
from app.db import get_session_factory
from app.models import DownloadJob, Episode, EpisodeStatus, Title, TitleKind


@pytest.fixture()
def home(tmp_path, monkeypatch):
    """Pretend tmp_path is the user's home directory."""
    monkeypatch.setattr(imports_api, "_home", lambda: tmp_path)
    return tmp_path


def _seed_episode(name="Show", season=1, number=2, filename=None):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name=name, year=2020)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=season,
            number=number,
            name=filename or f"{name}.S{season:02d}E{number:02d}",
            filename=filename or f"{name}.S{season:02d}E{number:02d}.1080p.mkv",
            file_url=f"http://ftp6.circleftp.net/FILE/{name}/x.mkv",
            size_bytes=1000,
            status=EpisodeStatus.AVAILABLE,
        )
        session.add(episode)
        session.commit()
        session.refresh(title)
        session.refresh(episode)
        return title.id, episode.id
    finally:
        session.close()


def _write(path: Path, content=b"x" * 1234):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(content)
    return path


def test_scan_suggests_matching_episode_and_skips_hidden(client, home):
    _title_id, episode_id = _seed_episode()
    downloads = home / "Downloads" / "Videos"
    _write(downloads / "Show.S01E02.1080p.mkv")
    _write(downloads / "Random.Movie.2020.mkv")
    _write(downloads / ".hidden" / "Show.S01E02.hidden.mkv")
    _write(downloads / "notes.txt")

    r = client.post("/api/import/scan", json={})
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["path"] == str(downloads)
    items = {Path(i["path"]).name: i for i in body["items"]}
    assert set(items) == {"Show.S01E02.1080p.mkv", "Random.Movie.2020.mkv"}
    show = items["Show.S01E02.1080p.mkv"]
    assert show["parsed_episode"] == {"season": 1, "episode": 2}
    assert show["size_bytes"] == 1234
    assert show["parent_name"] == "Videos"
    assert len(show["suggestions"]) == 1
    suggestion = show["suggestions"][0]
    assert suggestion["episode_id"] == episode_id
    assert suggestion["title_name"] == "Show"
    assert suggestion["season_number"] == 1
    assert suggestion["number"] == 2
    assert suggestion["score"] > 0
    random_item = items["Random.Movie.2020.mkv"]
    assert random_item["parsed_episode"] is None
    assert random_item["suggestions"] == []


def test_scan_outside_home_400_and_missing_folder(client, home):
    r = client.post("/api/import/scan", json={"path": "/etc"})
    assert r.status_code == 400, r.text
    assert "home" in r.json()["detail"].lower()

    r = client.post("/api/import/scan", json={"path": "~/Downloads/DoesNotExist"})
    assert r.status_code == 400, r.text
    assert "not found" in r.json()["detail"].lower()


def test_commit_episode_moves_file_and_records_job(client, home, tmp_path):
    title_id, episode_id = _seed_episode()
    src = _write(home / "Downloads" / "Videos" / "Show.S01E02.1080p.mkv")
    library = tmp_path / "library"

    r = client.post(
        "/api/import/commit",
        json={"items": [{"src_path": str(src), "episode_id": episode_id}]},
    )
    assert r.status_code == 200, r.text
    [result] = r.json()["results"]
    assert result["ok"] is True, result
    dest = Path(result["dest_path"])
    assert dest == (
        library / "TV" / "Show (2020)" / "Season 01" / "Show.S01E02.1080p.mkv"
    )
    assert dest.is_file() and dest.stat().st_size == 1234
    assert not src.exists()

    detail = client.get(f"/api/titles/{title_id}").json()
    episode = next(e for e in detail["episodes"] if e["id"] == episode_id)
    assert episode["status"] == "downloaded"
    assert episode["watched_at"] is None

    jobs = client.get("/api/downloads").json()
    complete = [j for j in jobs if j["episode_id"] == episode_id]
    assert len(complete) == 1
    assert complete[0]["status"] == "complete"
    assert complete[0]["dest_path"] == str(dest)
    assert complete[0]["bytes_downloaded"] == 1234


def test_commit_dest_exists_is_per_item_error(client, home, tmp_path):
    _title_id, episode_id = _seed_episode()
    other_title, other_episode = _seed_episode(
        name="Other", season=1, number=1, filename="Other.S01E01.1080p.mkv"
    )
    src = _write(home / "Downloads" / "Videos" / "Show.S01E02.1080p.mkv")
    src2 = _write(home / "Downloads" / "Videos" / "Other.S01E01.1080p.mkv")
    dest = (
        tmp_path
        / "library"
        / "TV"
        / "Show (2020)"
        / "Season 01"
        / "Show.S01E02.1080p.mkv"
    )
    _write(dest, b"taken")

    r = client.post(
        "/api/import/commit",
        json={
            "items": [
                {"src_path": str(src), "episode_id": episode_id},
                {"src_path": str(src2), "episode_id": other_episode},
            ]
        },
    )
    assert r.status_code == 200, r.text
    results = r.json()["results"]
    assert results[0]["ok"] is False
    assert "already exists" in results[0]["error"]
    assert src.exists()  # untouched
    assert results[1]["ok"] is True  # other items still commit


def test_commit_new_movie_creates_title(client, home, tmp_path):
    src = _write(home / "Downloads" / "Videos" / "Some.Movie.2020.1080p.mkv")
    r = client.post(
        "/api/import/commit",
        json={
            "items": [
                {
                    "src_path": str(src),
                    "new_movie": {"name": "Some Movie", "year": 2020},
                }
            ]
        },
    )
    assert r.status_code == 200, r.text
    [result] = r.json()["results"]
    assert result["ok"] is True, result
    dest = Path(result["dest_path"])
    assert dest == (
        tmp_path
        / "library"
        / "Movies"
        / "Some Movie (2020)"
        / "Some.Movie.2020.1080p.mkv"
    )
    assert dest.is_file()

    movies = client.get("/api/titles?kind=movie").json()
    assert len(movies) == 1
    assert movies[0]["name"] == "Some Movie"
    assert movies[0]["year"] == 2020
    detail = client.get(f"/api/titles/{movies[0]['id']}").json()
    assert len(detail["episodes"]) == 1
    assert detail["episodes"][0]["status"] == "downloaded"


def test_commit_exactly_one_target_validated(client, home):
    src = _write(home / "Downloads" / "Videos" / "x.mkv")
    r = client.post(
        "/api/import/commit",
        json={
            "items": [
                {
                    "src_path": str(src),
                    "episode_id": 1,
                    "new_movie": {"name": "X"},
                }
            ]
        },
    )
    assert r.status_code == 422, r.text
    r = client.post("/api/import/commit", json={"items": [{"src_path": str(src)}]})
    assert r.status_code == 422, r.text
    assert src.exists()


def test_commit_src_outside_home_is_item_error(client, home):
    r = client.post(
        "/api/import/commit",
        json={
            "items": [
                {
                    "src_path": "/etc/hostname",
                    "new_movie": {"name": "Nope", "year": None},
                }
            ]
        },
    )
    assert r.status_code == 200, r.text
    [result] = r.json()["results"]
    assert result["ok"] is False
    assert "home" in result["error"].lower()
