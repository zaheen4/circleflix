"""Generalized delete-files endpoint + library-stats scope fields.

Safety semantics under test (tmp library only):
* Candidates = status == downloaded partitioned by watched_at scope
  (``watched``: watched_at NOT NULL; ``unwatched``: IS NULL), scoped by
  optional title_id / season (season NULL treated as 1, matching the
  season-watched endpoint; season requires a title).
* Only complete-job dests resolving INSIDE the library are unlinked,
  deduped by resolved path. Fallback: when no complete job resolves to
  an existing inside-library file, the derived canonical dest
  (``dest_path_for(library_path, title, episode)``) is used if it is
  inside the library and exists — rescuing episodes whose job rows were
  cleared (Clear-finished) while files remain at the layout path. A
  usable job dest always wins over a derived file. Outside / missing /
  no-dest-and-no-derived-file / unlink-failed dests are counted in
  ``skipped`` and their files left intact.
* Every candidate flips to ``available`` (watched_at preserved) and its
  complete DownloadJob rows are deleted (committed BEFORE unlinking,
  mirroring title-delete); error/queued/active rows are untouched. This
  includes skipped candidates: they no longer point at a file we refused
  to delete and can be re-downloaded. Chosen flip rule for the absent
  case: a candidate with no usable job dest and no file at the derived
  path flips too (nothing on disk to lose; ``available`` is honest) —
  episodes whose file exists at the derived path are instead rescued by
  the fallback and deleted, never skipped-then-flipped.
* A dest also referenced by a complete job of a NON-candidate episode is
  protected (never unlinked) so the other episode's file survives.
* Stats: ``watched_downloaded_count`` = candidate episodes (including
  missing-file / outside-dest / no-job ones); ``watched_downloaded_bytes``
  = st_size summed over existing dest files deduped by resolved path,
  inside-the-library dests only (missing files contribute 0).
"""

from datetime import datetime, timezone
from pathlib import Path

from app.db import get_session_factory
from app.downloads.worker import dest_path_for
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Season,
    Title,
    TitleKind,
)


def _seed_title(name="Show"):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name=name, year=2020)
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
            filename=f"show.s{season}e{number}.mkv" if season else "show.mkv",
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


def _write(path: Path, content=b"x" * 10):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(content)
    return path


def _derived_dest(title_id, episode_id, library_root):
    """Canonical layout dest via worker.dest_path_for (never hand-built)."""
    session = get_session_factory()()
    try:
        title = session.get(Title, title_id)
        episode = session.get(Episode, episode_id)
        return dest_path_for(library_root, title, episode)
    finally:
        session.close()


def _episode(episode_id):
    session = get_session_factory()()
    try:
        ep = session.get(Episode, episode_id)
        return {
            "status": str(getattr(ep.status, "value", ep.status)),
            "watched_at": ep.watched_at,
        }
    finally:
        session.close()


def _jobs_for(title_id, episode_id):
    session = get_session_factory()()
    try:
        rows = (
            session.query(DownloadJob)
            .filter_by(title_id=title_id, episode_id=episode_id)
            .all()
        )
        return [(str(getattr(j.status, "value", j.status)), j.dest_path) for j in rows]
    finally:
        session.close()


def _post(client, payload):
    body = {"scope": "watched", **payload}
    r = client.post("/api/library/delete-files", json=body)
    assert r.status_code == 200, r.text
    return r.json()


def _post_unwatched(client, payload):
    body = {"scope": "unwatched", **payload}
    r = client.post("/api/library/delete-files", json=body)
    assert r.status_code == 200, r.text
    return r.json()


# --------------------------------------------------------------- title scope


def test_title_scope_only_deletes_that_titles_watched_downloaded(client, tmp_path):
    t1 = _seed_title("One")
    t2 = _seed_title("Two")
    lib = tmp_path / "library"
    hit = _seed_episode(t1, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    hit_file = _write(lib / "One" / "a.mkv", b"x" * 100)
    _seed_job(t1, hit, hit_file)
    other_title = _seed_episode(t2, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    other_file = _write(lib / "Two" / "a.mkv", b"x" * 50)
    _seed_job(t2, other_title, other_file)

    body = _post(client, {"title_id": t1})

    assert body == {
        "deleted_files": 1,
        "freed_bytes": 100,
        "skipped": 0,
        "episode_ids": [hit],
    }
    assert not hit_file.exists()
    assert other_file.exists()  # other title untouched
    assert _episode(other_title)["status"] == "downloaded"
    # Watched history preserved, status flipped, complete jobs gone.
    after = _episode(hit)
    assert after["status"] == "available"
    assert after["watched_at"] is not None
    assert _jobs_for(t1, hit) == []


def test_global_scope_deletes_across_titles(client, tmp_path):
    t1 = _seed_title("One")
    t2 = _seed_title("Two")
    lib = tmp_path / "library"
    e1 = _seed_episode(t1, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    f1 = _write(lib / "One" / "a.mkv", b"x" * 10)
    _seed_job(t1, e1, f1)
    e2 = _seed_episode(t2, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    f2 = _write(lib / "Two" / "a.mkv", b"x" * 20)
    _seed_job(t2, e2, f2)

    body = _post(client, {})

    assert body["deleted_files"] == 2
    assert body["freed_bytes"] == 30
    assert body["skipped"] == 0
    assert body["episode_ids"] == [e1, e2]
    assert not f1.exists() and not f2.exists()


def test_season_scope_and_null_season_treated_as_one(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    s1e1 = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    f1 = _write(lib / "a.mkv")
    _seed_job(t, s1e1, f1)
    s1null = _seed_episode(t, None, 9, EpisodeStatus.DOWNLOADED, watched=True)
    fnull = _write(lib / "null.mkv")
    _seed_job(t, s1null, fnull)
    s2e1 = _seed_episode(t, 2, 1, EpisodeStatus.DOWNLOADED, watched=True)
    f2 = _write(lib / "b.mkv")
    _seed_job(t, s2e1, f2)

    body = _post(client, {"title_id": t, "season": 1})

    assert body["deleted_files"] == 2
    assert body["episode_ids"] == [s1e1, s1null]
    assert not f1.exists() and not fnull.exists()
    assert f2.exists()  # season 2 untouched
    assert _episode(s2e1)["status"] == "downloaded"


# -------------------------------------------------------------- exclusions


def test_watched_not_downloaded_and_downloaded_not_watched_untouched(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    watched_avail = _seed_episode(t, 1, 1, EpisodeStatus.AVAILABLE, watched=True)
    f1 = _write(lib / "a.mkv")
    _seed_job(t, watched_avail, f1)
    unwatched_dl = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED, watched=False)
    f2 = _write(lib / "b.mkv")
    _seed_job(t, unwatched_dl, f2)
    downloading = _seed_episode(t, 1, 3, EpisodeStatus.DOWNLOADING, watched=True)
    f3 = _write(lib / "c.mkv")
    _seed_job(t, downloading, f3)

    body = _post(client, {"title_id": t})

    assert body == {
        "deleted_files": 0,
        "freed_bytes": 0,
        "skipped": 0,
        "episode_ids": [],
    }
    assert f1.exists() and f2.exists() and f3.exists()
    assert _episode(watched_avail)["status"] == "available"
    assert _episode(unwatched_dl)["status"] == "downloaded"
    assert _episode(downloading)["status"] == "downloading"


def test_outside_library_dest_skipped_file_intact(client, tmp_path):
    t = _seed_title()
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    outside = _write(tmp_path / "elsewhere" / "outside.mkv", b"x" * 42)
    _seed_job(t, ep, outside)
    watched_before = _episode(ep)["watched_at"]

    body = _post(client, {"title_id": t})

    assert body["deleted_files"] == 0
    assert body["freed_bytes"] == 0
    assert body["skipped"] == 1
    assert body["episode_ids"] == [ep]
    assert outside.exists()
    after = _episode(ep)
    assert after["status"] == "available"  # flipped despite skipped dest
    assert after["watched_at"] == watched_before
    assert _jobs_for(t, ep) == []


def test_no_complete_job_skipped_and_flipped(client, tmp_path):
    t = _seed_title()
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    # An error job exists but no complete job/dest: skipped, and the
    # error row is NOT deleted (only complete rows are).
    err_file = _write(tmp_path / "library" / "partial.mkv")
    _seed_job(t, ep, err_file, status=DownloadJobStatus.ERROR)

    body = _post(client, {"title_id": t})

    assert body["deleted_files"] == 0
    assert body["skipped"] == 1
    assert body["episode_ids"] == [ep]
    assert err_file.exists()
    assert _episode(ep)["status"] == "available"
    assert [s for s, _ in _jobs_for(t, ep)] == ["error"]


def test_shared_dest_deleted_once_both_flipped(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    e1 = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    e2 = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED, watched=True)
    shared = _write(lib / "packed.mkv", b"x" * 70)
    _seed_job(t, e1, shared)
    _seed_job(t, e2, shared)

    body = _post(client, {"title_id": t})

    assert body["deleted_files"] == 1
    assert body["freed_bytes"] == 70
    assert body["skipped"] == 0
    assert body["episode_ids"] == [e1, e2]
    assert not shared.exists()
    assert _episode(e1)["status"] == "available"
    assert _episode(e2)["status"] == "available"
    assert _jobs_for(t, e1) == [] and _jobs_for(t, e2) == []


def test_dest_shared_with_non_candidate_is_protected(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    cand = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    other = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED, watched=False)
    shared = _write(lib / "packed.mkv", b"x" * 70)
    _seed_job(t, cand, shared)
    _seed_job(t, other, shared)

    body = _post(client, {"title_id": t})

    assert body["deleted_files"] == 0
    assert body["skipped"] == 1
    assert shared.exists()  # unwatched episode's file survives
    assert _episode(cand)["status"] == "available"
    assert _episode(other)["status"] == "downloaded"
    assert [s for s, _ in _jobs_for(t, other)] == ["complete"]


def test_error_job_of_candidate_retained_file_kept(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    done = _write(lib / "done.mkv", b"x" * 5)
    partial = _write(lib / "partial.mkv", b"x" * 5)
    _seed_job(t, ep, done)
    _seed_job(t, ep, partial, status=DownloadJobStatus.ERROR)

    body = _post(client, {"title_id": t})

    assert body["deleted_files"] == 1
    assert not done.exists()
    assert partial.exists()  # only complete dests are unlinked
    assert [s for s, _ in _jobs_for(t, ep)] == ["error"]


def test_unknown_title_404(client):
    r = client.post(
        "/api/library/delete-files", json={"scope": "watched", "title_id": 9999}
    )
    assert r.status_code == 404


def test_no_candidates_returns_zeros(client):
    body = _post(client, {"title_id": None, "season": None})
    assert body == {
        "deleted_files": 0,
        "freed_bytes": 0,
        "skipped": 0,
        "episode_ids": [],
    }


# -------------------------------------------------------------------- stats


def test_stats_watched_fields_match_candidate_set(client, tmp_path):
    """Count = candidate episodes (missing/outside still count);
    bytes = existing inside-library dest sizes deduped by resolved path."""
    t = _seed_title()
    lib = tmp_path / "library"
    a = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    fa = _write(lib / "a.mkv", b"x" * 100)
    _seed_job(t, a, fa)
    b = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED, watched=True)
    _seed_job(t, b, lib / "missing.mkv")  # counts, 0 bytes
    c = _seed_episode(t, 1, 3, EpisodeStatus.DOWNLOADED, watched=True)
    outside = _write(tmp_path / "outside.mkv", b"x" * 999)
    _seed_job(t, c, outside)  # counts, bytes excluded (outside library)
    d = _seed_episode(t, 1, 4, EpisodeStatus.DOWNLOADED, watched=True)
    _seed_job(t, d, fa)  # shared with a: bytes counted once
    e = _seed_episode(t, 1, 5, EpisodeStatus.DOWNLOADED, watched=False)
    _seed_job(t, e, _write(lib / "e.mkv", b"x" * 500))  # not watched: excluded
    f = _seed_episode(t, 1, 6, EpisodeStatus.AVAILABLE, watched=True)
    _seed_job(t, f, _write(lib / "f.mkv", b"x" * 500))  # not downloaded: excluded
    g = _seed_episode(t, 1, 7, EpisodeStatus.DOWNLOADED, watched=True)
    # g: candidate with no complete job at all: counts, 0 bytes.

    r = client.get("/api/library/stats")
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["watched_downloaded_count"] == 5  # a,b,c,d,g
    assert body["watched_downloaded_bytes"] == 100

    # After deleting title scope, stats drop to zero and files are gone.
    _post(client, {"title_id": t})
    body = client.get("/api/library/stats").json()
    assert body["watched_downloaded_count"] == 0
    assert body["watched_downloaded_bytes"] == 0
    assert not fa.exists()
    assert outside.exists()  # never unlinked, but episode flipped out of stats


# ------------------------------------------------- derived-dest fallback
# Regression: Clear-finished deleted the complete DownloadJob rows while
# the files stayed at the canonical library layout, so stats reported
# watched_downloaded_bytes=0 and delete-files skipped every episode.


def test_no_job_rows_derived_file_counted_in_stats_and_deleted(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    # NO job rows at all (as after Clear-finished); file only at the
    # canonical layout dest derived via dest_path_for.
    derived = _write(_derived_dest(t, ep, lib), b"x" * 123)
    watched_before = _episode(ep)["watched_at"]

    stats = client.get("/api/library/stats").json()
    assert stats["watched_downloaded_count"] == 1
    assert stats["watched_downloaded_bytes"] == 123

    body = _post(client, {"title_id": t})

    assert body == {
        "deleted_files": 1,
        "freed_bytes": 123,
        "skipped": 0,
        "episode_ids": [ep],
    }
    assert not derived.exists()
    after = _episode(ep)
    assert after["status"] == "available"
    assert after["watched_at"] == watched_before
    assert _jobs_for(t, ep) == []


def test_no_job_and_no_derived_file_skipped_and_flipped(client, tmp_path):
    """Absent-file case (chosen rule, see module docstring): skipped,
    watched_at preserved, and status DOES flip to available — nothing
    exists at the job dest (none) or the derived path to lose."""
    t = _seed_title()
    lib = tmp_path / "library"
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    assert not _derived_dest(t, ep, lib).exists()
    watched_before = _episode(ep)["watched_at"]

    stats = client.get("/api/library/stats").json()
    assert stats["watched_downloaded_count"] == 1
    assert stats["watched_downloaded_bytes"] == 0

    body = _post(client, {"title_id": t})

    assert body == {
        "deleted_files": 0,
        "freed_bytes": 0,
        "skipped": 1,
        "episode_ids": [ep],
    }
    after = _episode(ep)
    assert after["status"] == "available"
    assert after["watched_at"] == watched_before
    assert _jobs_for(t, ep) == []


def test_job_dest_elsewhere_inside_library_wins_over_derived(client, tmp_path):
    """Precedence: a usable complete-job dest pointing elsewhere inside
    the library is THE dest — stats count it (not the derived file) and
    delete unlinks it only, leaving any derived-layout file intact."""
    t = _seed_title()
    lib = tmp_path / "library"
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    job_file = _write(lib / "custom" / "renamed.mkv", b"x" * 77)
    _seed_job(t, ep, job_file)
    derived = _write(_derived_dest(t, ep, lib), b"x" * 55)

    stats = client.get("/api/library/stats").json()
    assert stats["watched_downloaded_count"] == 1
    assert stats["watched_downloaded_bytes"] == 77

    body = _post(client, {"title_id": t})

    assert body == {
        "deleted_files": 1,
        "freed_bytes": 77,
        "skipped": 0,
        "episode_ids": [ep],
    }
    assert not job_file.exists()
    assert derived.exists()  # fallback never overrides a usable job dest
    assert _episode(ep)["status"] == "available"
    assert _jobs_for(t, ep) == []


def test_missing_job_dest_falls_back_to_derived_file(client, tmp_path):
    """Job dest recorded but its file is gone: the derived file (when it
    exists inside the library) is the rescued dest for both stats and
    delete; the missing job dest is counted skipped."""
    t = _seed_title()
    lib = tmp_path / "library"
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    _seed_job(t, ep, lib / "gone.mkv")  # complete row, file absent
    derived = _write(_derived_dest(t, ep, lib), b"x" * 42)
    watched_before = _episode(ep)["watched_at"]

    stats = client.get("/api/library/stats").json()
    assert stats["watched_downloaded_count"] == 1
    assert stats["watched_downloaded_bytes"] == 42

    body = _post(client, {"title_id": t})

    assert body == {
        "deleted_files": 1,
        "freed_bytes": 42,
        "skipped": 1,  # the missing job-dest entry
        "episode_ids": [ep],
    }
    assert not derived.exists()
    after = _episode(ep)
    assert after["status"] == "available"
    assert after["watched_at"] == watched_before
    assert _jobs_for(t, ep) == []


def test_alt_named_file_in_season_dir_found_by_episode_tag(client, tmp_path):
    """Manually imported release with a different filename than the
    canonical library name: the season-folder tag scan rescues it for
    both stats bytes and deletion."""
    t = _seed_title()
    lib = tmp_path / "library"
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    # No job rows at all; canonical derived file does NOT exist.
    canonical = _derived_dest(t, ep, lib)
    assert not canonical.exists()
    alt = _write(
        canonical.parent / "Some.Release.S01E01.1080p.WEB-DL.x264-GRP.mkv",
        b"y" * 99,
    )
    watched_before = _episode(ep)["watched_at"]

    stats = client.get("/api/library/stats").json()
    assert stats["watched_downloaded_count"] == 1
    assert stats["watched_downloaded_bytes"] == 99

    body = _post(client, {"title_id": t})

    assert body["deleted_files"] == 1
    assert body["freed_bytes"] == 99
    assert not alt.exists()
    after = _episode(ep)
    assert after["status"] == "available"
    assert after["watched_at"] == watched_before


# ------------------------------------------------------------- unwatched scope


def test_unwatched_scope_deletes_only_unwatched(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    watched_ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    watched_file = _write(lib / "watched.mkv", b"x" * 100)
    _seed_job(t, watched_ep, watched_file)
    unwatched_ep = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED)
    unwatched_file = _write(lib / "unwatched.mkv", b"x" * 200)
    _seed_job(t, unwatched_ep, unwatched_file)
    watched_before = _episode(watched_ep)["watched_at"]

    body = _post_unwatched(client, {"title_id": t})

    assert body == {
        "deleted_files": 1,
        "freed_bytes": 200,
        "skipped": 0,
        "episode_ids": [unwatched_ep],
    }
    assert not unwatched_file.exists()
    assert watched_file.exists()  # watched scope partition respected
    after_u = _episode(unwatched_ep)
    assert after_u["status"] == "available"
    assert after_u["watched_at"] is None  # never modified
    after_w = _episode(watched_ep)
    assert after_w["status"] == "downloaded"
    assert after_w["watched_at"] == watched_before
    assert _jobs_for(t, unwatched_ep) == []
    assert len(_jobs_for(t, watched_ep)) == 1


def test_scope_partition_matrix_and_stats(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    w_dl = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED, watched=True)
    w_file = _write(lib / "w.mkv", b"x" * 100)
    _seed_job(t, w_dl, w_file)
    w_before = _episode(w_dl)["watched_at"]
    u_dl = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED)
    u_file = _write(lib / "u.mkv", b"x" * 200)
    _seed_job(t, u_dl, u_file)
    w_avail = _seed_episode(t, 1, 3, EpisodeStatus.AVAILABLE, watched=True)
    w_avail_file = _write(lib / "w-avail.mkv", b"x" * 300)
    _seed_job(t, w_avail, w_avail_file)
    u_avail = _seed_episode(t, 1, 4, EpisodeStatus.AVAILABLE)
    u_avail_file = _write(lib / "u-avail.mkv", b"x" * 400)
    _seed_job(t, u_avail, u_avail_file)

    stats = client.get("/api/library/stats").json()
    assert stats["watched_downloaded_count"] == 1
    assert stats["watched_downloaded_bytes"] == 100
    assert stats["unwatched_downloaded_count"] == 1
    assert stats["unwatched_downloaded_bytes"] == 200

    body = _post(client, {})
    assert body["episode_ids"] == [w_dl]
    assert not w_file.exists()
    assert u_file.exists()
    assert _episode(w_dl)["status"] == "available"
    assert _episode(w_dl)["watched_at"] == w_before

    body = _post_unwatched(client, {})
    assert body["episode_ids"] == [u_dl]
    assert not u_file.exists()
    assert w_avail_file.exists() and u_avail_file.exists()
    assert _episode(u_dl)["status"] == "available"
    assert _episode(u_dl)["watched_at"] is None
    assert _episode(w_avail)["status"] == "available"

    stats = client.get("/api/library/stats").json()
    assert stats["watched_downloaded_count"] == 0
    assert stats["unwatched_downloaded_count"] == 0


def test_unwatched_title_and_season_scoping(client, tmp_path):
    t1 = _seed_title("One")
    t2 = _seed_title("Two")
    lib = tmp_path / "library"
    ep_t1_s1 = _seed_episode(t1, 1, 1, EpisodeStatus.DOWNLOADED)
    f1 = _write(lib / "t1s1.mkv", b"x" * 10)
    _seed_job(t1, ep_t1_s1, f1)
    ep_t1_s2 = _seed_episode(t1, 2, 1, EpisodeStatus.DOWNLOADED)
    f2 = _write(lib / "t1s2.mkv", b"x" * 20)
    _seed_job(t1, ep_t1_s2, f2)
    ep_t2_s2 = _seed_episode(t2, 2, 1, EpisodeStatus.DOWNLOADED)
    f3 = _write(lib / "t2s2.mkv", b"x" * 40)
    _seed_job(t2, ep_t2_s2, f3)

    body = _post_unwatched(client, {"title_id": t1, "season": 2})
    assert body["episode_ids"] == [ep_t1_s2]
    assert body["freed_bytes"] == 20
    assert f1.exists() and f3.exists()
    assert not f2.exists()


def test_unwatched_shared_dest_counted_once(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    shared = _write(lib / "shared.mkv", b"x" * 100)
    ep1 = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED)
    ep2 = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED)
    _seed_job(t, ep1, shared)
    _seed_job(t, ep2, shared)

    stats = client.get("/api/library/stats").json()
    assert stats["unwatched_downloaded_count"] == 2
    assert stats["unwatched_downloaded_bytes"] == 100  # counted once

    body = _post_unwatched(client, {"title_id": t})
    assert body == {
        "deleted_files": 1,
        "freed_bytes": 100,
        "skipped": 0,
        "episode_ids": [ep1, ep2],
    }
    assert not shared.exists()
    assert _episode(ep1)["status"] == "available"
    assert _episode(ep2)["status"] == "available"


def test_unwatched_outside_library_skipped(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    lib.mkdir(parents=True, exist_ok=True)
    ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED)
    outside = _write(tmp_path / "outside.mkv", b"x" * 999)
    _seed_job(t, ep, outside)

    body = _post_unwatched(client, {"title_id": t})
    assert body["deleted_files"] == 0
    assert body["skipped"] == 1
    assert outside.exists()
    after = _episode(ep)
    assert after["status"] == "available"  # flips per the shared flip rule
    assert after["watched_at"] is None


def test_unwatched_no_job_derived_and_tag_scan_dests(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    ep_derived = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED)
    derived = _write(_derived_dest(t, ep_derived, lib), b"x" * 123)
    ep_tag = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED)
    canonical = _derived_dest(t, ep_tag, lib)
    assert not canonical.exists()
    alt = _write(
        canonical.parent / "Some.Release.S01E02.1080p.WEB-DL.x264-GRP.mkv",
        b"y" * 99,
    )

    body = _post_unwatched(client, {"title_id": t})
    assert body["deleted_files"] == 2
    assert body["freed_bytes"] == 222
    assert not derived.exists()
    assert not alt.exists()
    assert _episode(ep_derived)["watched_at"] is None
    assert _episode(ep_tag)["watched_at"] is None


def test_unwatched_active_and_paused_excluded(client, tmp_path):
    t = _seed_title()
    lib = tmp_path / "library"
    active_ep = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADING)
    active_file = _write(lib / "active.mkv", b"x" * 10)
    _seed_job(t, active_ep, active_file)
    queued_ep = _seed_episode(t, 1, 2, EpisodeStatus.QUEUED)
    queued_file = _write(lib / "queued.mkv", b"x" * 20)
    _seed_job(t, queued_ep, queued_file)

    body = _post_unwatched(client, {"title_id": t})
    assert body == {
        "deleted_files": 0,
        "freed_bytes": 0,
        "skipped": 0,
        "episode_ids": [],
    }
    assert active_file.exists() and queued_file.exists()
    assert _episode(active_ep)["status"] == "downloading"
    assert _episode(queued_ep)["status"] == "queued"


def test_stats_unwatched_fields_match_candidate_set(client, tmp_path):
    """Mirror of the watched stats fixture, inverted partition."""
    t = _seed_title()
    lib = tmp_path / "library"
    a = _seed_episode(t, 1, 1, EpisodeStatus.DOWNLOADED)
    fa = _write(lib / "a.mkv", b"x" * 100)
    _seed_job(t, a, fa)
    b = _seed_episode(t, 1, 2, EpisodeStatus.DOWNLOADED)
    _seed_job(t, b, lib / "missing.mkv")  # counts, 0 bytes
    c = _seed_episode(t, 1, 3, EpisodeStatus.DOWNLOADED)
    outside = _write(tmp_path / "outside.mkv", b"x" * 999)
    _seed_job(t, c, outside)  # counts, bytes excluded (outside library)
    d = _seed_episode(t, 1, 4, EpisodeStatus.DOWNLOADED)
    _seed_job(t, d, fa)  # shared with a: bytes counted once
    e = _seed_episode(t, 1, 5, EpisodeStatus.DOWNLOADED, watched=True)
    _seed_job(t, e, _write(lib / "e.mkv", b"x" * 500))  # watched: excluded
    f = _seed_episode(t, 1, 6, EpisodeStatus.AVAILABLE)
    _seed_job(t, f, _write(lib / "f.mkv", b"x" * 500))  # not downloaded: excluded
    g = _seed_episode(t, 1, 7, EpisodeStatus.DOWNLOADED)  # no job: counts, 0 bytes

    r = client.get("/api/library/stats")
    assert r.status_code == 200, r.text
    body = r.json()
    assert body["unwatched_downloaded_count"] == 5  # a,b,c,d,g
    assert body["unwatched_downloaded_bytes"] == 100
    assert body["watched_downloaded_count"] == 1  # e only
    assert body["watched_downloaded_bytes"] == 500


def test_delete_files_validation(client):
    bad_scope = client.post("/api/library/delete-files", json={"scope": "everything"})
    assert bad_scope.status_code == 422

    season_no_title = client.post(
        "/api/library/delete-files",
        json={"scope": "unwatched", "season": 1},
    )
    assert season_no_title.status_code == 422, season_no_title.text
    assert "title_id" in season_no_title.json()["detail"]

    unknown_title = client.post(
        "/api/library/delete-files",
        json={"scope": "unwatched", "title_id": 9999},
    )
    assert unknown_title.status_code == 404
