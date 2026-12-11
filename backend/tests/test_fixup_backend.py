"""Fixup regressions: SSE generator task leak + on-disk library stats.

Offline/deterministic only: the SSE generator is driven directly with a
fake subscriber queue (no network, no time-based sleeps), and library
stats run against a tmp_path library tree.
"""

import asyncio
import collections
import json
import shutil
from types import SimpleNamespace

import pytest

from app.api.downloads import stream_downloads
from app.db import get_session_factory
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
    TitleKind,
)


# --------------------------------------------------------------------- SSE leak


class _FakeSseWorker:
    """Minimal stand-in for DownloadWorker's subscriber surface."""

    def __init__(self):
        self.queue: asyncio.Queue = asyncio.Queue()
        self.dropped = asyncio.Event()
        self.snapshot_data = [{"id": 1, "status": "active"}]
        self.unsubscribed = False

    def subscribe(self):
        return self.queue

    def subscriber_dropped_event(self, queue):
        return self.dropped

    def snapshot(self):
        return [dict(row) for row in self.snapshot_data]

    def unsubscribe(self, queue):
        self.unsubscribed = True


def _waiter_count(event) -> int:
    waiters = getattr(event, "_waiters", None)
    return len(waiters) if waiters is not None else 0


def test_sse_generator_does_not_leak_tasks_or_waiters_per_snapshot():
    """Each delivered snapshot races queue.get() against dropped.wait();
    the losing task must be cancelled, not discarded still pending."""

    async def scenario(n=25):
        worker = _FakeSseWorker()
        request = SimpleNamespace(
            app=SimpleNamespace(
                state=SimpleNamespace(download_worker=worker)
            )
        )
        response = await stream_downloads(request)
        gen = response.body_iterator
        try:
            first = await gen.__anext__()
            assert json.loads(first[len("data: "):]) == worker.snapshot_data

            baseline_tasks = len(asyncio.all_tasks())
            assert _waiter_count(worker.dropped) == 0

            for i in range(n):
                worker.queue.put_nowait([{"id": 1, "status": "active", "n": i}])
                item = await gen.__anext__()
                payload = json.loads(item[len("data: "):])
                assert payload[0]["n"] == i
                # Between snapshots the generator is suspended at yield:
                # no per-snapshot task/waiter may be left behind.
                assert _waiter_count(worker.dropped) <= 1
                assert len(asyncio.all_tasks()) <= baseline_tasks + 2

            # Let any cancelled tasks finish settling (yield, not sleep).
            for _ in range(3):
                await asyncio.sleep(0)
            assert len(asyncio.all_tasks()) <= baseline_tasks + 2
            assert _waiter_count(worker.dropped) <= 1
        finally:
            await gen.aclose()
        assert worker.unsubscribed

    asyncio.run(scenario())


def test_sse_generator_ends_when_subscriber_dropped():
    """Drop-win path preserved: setting the dropped event ends the
    generator (EventSource reconnects for a fresh snapshot)."""

    async def scenario():
        worker = _FakeSseWorker()
        request = SimpleNamespace(
            app=SimpleNamespace(state=SimpleNamespace(download_worker=worker))
        )
        response = await stream_downloads(request)
        gen = response.body_iterator
        await gen.__anext__()  # initial snapshot
        worker.dropped.set()
        with pytest.raises(StopAsyncIteration):
            await gen.__anext__()
        assert worker.unsubscribed

    asyncio.run(scenario())


# ---------------------------------------------------------------- library stats


def _usage(monkeypatch):
    usage = collections.namedtuple("usage", "total used free")(
        total=10_000, used=9_000, free=1_000
    )
    monkeypatch.setattr(shutil, "disk_usage", lambda p: usage)


def _seed_complete_job(dest, *, title_name="Show"):
    session = get_session_factory()()
    try:
        title = Title(kind=TitleKind.TV, name=title_name, year=2020)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=1,
            number=1,
            name="E1",
            filename="show.s01e01.mkv",
            file_url="http://ftp6.circleftp.net/x.mkv",
            status=EpisodeStatus.DOWNLOADED,
        )
        session.add(episode)
        session.flush()
        job = DownloadJob(
            episode_id=episode.id,
            title_id=title.id,
            url="http://ftp6.circleftp.net/x.mkv",
            dest_path=str(dest),
            status=DownloadJobStatus.COMPLETE,
            bytes_downloaded=10,
            total_bytes=10,
        )
        session.add(job)
        session.commit()
        session.refresh(job)
        return job.id
    finally:
        session.close()


def test_library_stats_counts_nested_on_disk_files_not_symlink_outside(
    client, tmp_path, monkeypatch
):
    library = tmp_path / "library"
    nested = library / "TV" / "Show (2020)" / "Season 01"
    nested.mkdir(parents=True)
    (library / "top.mkv").write_bytes(b"x" * 100)
    (nested / "ep.mkv").write_bytes(b"x" * 250)

    outside_file = tmp_path / "outside.mkv"
    outside_file.write_bytes(b"x" * 999)
    (library / "link-outside.mkv").symlink_to(outside_file)

    outside_dir = tmp_path / "outside-dir"
    outside_dir.mkdir()
    (outside_dir / "hidden.mkv").write_bytes(b"x" * 777)
    (library / "link-dir").symlink_to(outside_dir, target_is_directory=True)

    _seed_complete_job(nested / "ep.mkv")
    _usage(monkeypatch)

    r = client.get("/api/library/stats")
    assert r.status_code == 200, r.text
    body = r.json()
    # 100 (top) + 250 (nested); symlink-to-outside file/dir contribute 0
    # even though ep.mkv also has a complete job row pointing at it.
    assert body["library_bytes"] == 350
    assert body["free_bytes"] == 1000
    assert body["total_bytes"] == 10000
    assert body["title_count"] == 1
    assert body["downloaded_episodes"] == 1
    assert body["watched_episodes"] == 0


def test_library_stats_missing_then_empty_library_is_zero(client, tmp_path, monkeypatch):
    _usage(monkeypatch)
    library = tmp_path / "library"
    assert not library.exists()

    r = client.get("/api/library/stats")
    assert r.status_code == 200, r.text
    assert r.json()["library_bytes"] == 0
    assert r.json()["free_bytes"] == 1000  # ancestor disk_usage still used

    library.mkdir(parents=True)
    r = client.get("/api/library/stats")
    assert r.status_code == 200, r.text
    assert r.json()["library_bytes"] == 0


def test_library_stats_survives_clear_finished(client, tmp_path, monkeypatch):
    """Regression: library_bytes used to derive from complete job rows,
    so clearing finished rows reported 0 despite files on disk."""
    library = tmp_path / "library"
    dest = library / "TV" / "Show (2020)" / "Season 01" / "ep.mkv"
    dest.parent.mkdir(parents=True)
    dest.write_bytes(b"x" * 4321)
    _seed_complete_job(dest)
    _usage(monkeypatch)

    before = client.get("/api/library/stats").json()
    assert before["library_bytes"] == 4321

    cleared = client.post(
        "/api/downloads/clear-finished", json={"statuses": ["complete"]}
    )
    assert cleared.status_code == 200, cleared.text
    assert cleared.json()["deleted"] == 1
    assert client.get("/api/downloads").json() == []
    assert dest.is_file()  # clear-finished never touches files

    after = client.get("/api/library/stats").json()
    assert after["library_bytes"] == 4321
