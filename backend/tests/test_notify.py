"""Download-complete notifications: platform dispatch, env opt-out,
exception swallowing, and the worker completion hook (exactly once)."""

import asyncio
import time
from types import SimpleNamespace

import pytest

from app.config import Settings
from app.db import init_db, open_session, reset_engine
from app.downloads.worker import DownloadWorker
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
    TitleKind,
)
from app.notify import (
    completion_message,
    notify_download_complete,
    schedule_download_complete,
)


class _RunRecorder:
    def __init__(self, returncode=0):
        self.returncode = returncode
        self.calls = []

    def __call__(self, argv, *, timeout):
        self.calls.append((list(argv), timeout))
        return SimpleNamespace(returncode=self.returncode)


# --------------------------------------------------------------------- env


@pytest.mark.parametrize("value", ["0", "false", "no", "off", " OFF ", "False"])
def test_notifications_disabled_by_env(value):
    run = _RunRecorder()
    assert (
        notify_download_complete(
            "Mr. Robot",
            "S01E02",
            platform_name="linux",
            env={"CIRCLEFLIX_NOTIFICATIONS": value},
            run_fn=run,
        )
        is False
    )
    assert run.calls == []


def test_message_composition():
    assert completion_message("Mr. Robot", "S01E02") == "Mr. Robot S01E02"
    assert completion_message("Mr. Robot", None) == "Mr. Robot"
    assert completion_message(None, "S01E02") == "S01E02"
    assert completion_message(None, None) == "Download complete"


# ------------------------------------------------------------------ dispatch


def test_linux_notify_send_argv():
    run = _RunRecorder()
    assert (
        notify_download_complete(
            "Mr. Robot", "S01E02", platform_name="linux", env={}, run_fn=run
        )
        is True
    )
    assert run.calls == [
        (
            [
                "notify-send",
                "-a",
                "CircleFlix",
                "Download complete",
                "Mr. Robot S01E02",
            ],
            5,
        )
    ]


def test_linux_notify_send_nonzero_is_failure():
    run = _RunRecorder(returncode=1)
    assert (
        notify_download_complete(
            "Mr. Robot", None, platform_name="linux", env={}, run_fn=run
        )
        is False
    )


def test_linux_missing_binary_swallowed():
    def boom(argv, *, timeout):
        raise FileNotFoundError("notify-send")

    assert (
        notify_download_complete(
            "Mr. Robot", None, platform_name="linux", env={}, run_fn=boom
        )
        is False
    )


def test_windows_plyer_dispatch():
    captured = {}

    def fake_notify(**kwargs):
        captured.update(kwargs)

    assert (
        notify_download_complete(
            "Mr. Robot",
            "S01E02",
            platform_name="win32",
            env={},
            plyer_notify=fake_notify,
        )
        is True
    )
    assert captured == {
        "title": "Download complete",
        "message": "Mr. Robot S01E02",
        "app_name": "CircleFlix",
        "timeout": 10,
    }


def test_windows_plyer_failure_swallowed():
    def boom(**kwargs):
        raise RuntimeError("no toast backend")

    assert (
        notify_download_complete(
            "Mr. Robot", None, platform_name="win32", env={}, plyer_notify=boom
        )
        is False
    )


def test_unsupported_platform_is_noop():
    run = _RunRecorder()
    assert (
        notify_download_complete(
            "Mr. Robot", None, platform_name="darwin", env={}, run_fn=run
        )
        is False
    )
    assert run.calls == []


# --------------------------------------------------------------- worker hook


def _seed_active_job(settings, *, name="Mr. Robot", season=1, number=2):
    session = open_session(settings)
    try:
        title = Title(kind=TitleKind.TV, name=name, year=2015)
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=season,
            number=number,
            name="Episode 2",
            filename="ep.mkv",
            file_url="http://ftp6.example/ep.mkv",
            size_bytes=1000,
            status=EpisodeStatus.DOWNLOADING,
        )
        session.add(episode)
        session.flush()
        job = DownloadJob(
            episode_id=episode.id,
            title_id=title.id,
            url="http://ftp6.example/ep.mkv",
            dest_path="/tmp/library/ep.mkv",
            status=DownloadJobStatus.ACTIVE,
            total_bytes=1000,
        )
        session.add(job)
        session.commit()
        return job.id
    finally:
        session.close()


def _wait_for_calls(calls, count, timeout=3.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if len(calls) >= count:
            return True
        time.sleep(0.01)
    return len(calls) >= count


def test_worker_completion_notifies_exactly_once(tmp_path):
    settings = Settings(db_path=tmp_path / "test.db", library_path=tmp_path / "library")
    init_db(settings)
    calls: list[tuple[str | None, str | None]] = []
    try:
        job_id = _seed_active_job(settings)
        worker = DownloadWorker(
            settings,
            notify_fn=lambda title, code: calls.append((title, code)),
        )
        complete = {"status": "complete", "completed": 1000, "total": 1000}
        assert worker._apply_status(job_id, complete) is True
        # Dispatch is async (off-loop thread fallback outside a loop):
        # delivery lands promptly but not necessarily before return.
        assert _wait_for_calls(calls, 1)
        assert calls == [("Mr. Robot", "S01E02")]
        # Second poll: job is no longer active, hook must not fire again.
        assert worker._apply_status(job_id, complete) is True
        time.sleep(0.3)
        assert calls == [("Mr. Robot", "S01E02")]
    finally:
        reset_engine()


def test_worker_non_complete_status_does_not_notify(tmp_path):
    settings = Settings(db_path=tmp_path / "test.db", library_path=tmp_path / "library")
    init_db(settings)
    calls: list[tuple[str | None, str | None]] = []
    try:
        job_id = _seed_active_job(settings)
        worker = DownloadWorker(
            settings,
            notify_fn=lambda title, code: calls.append((title, code)),
        )
        assert (
            worker._apply_status(
                job_id, {"status": "active", "completed": 10, "total": 1000}
            )
            is False
        )
        assert calls == []
    finally:
        reset_engine()


def test_worker_notify_failure_never_breaks_completion(tmp_path):
    settings = Settings(db_path=tmp_path / "test.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        job_id = _seed_active_job(settings)

        def boom(title, code):
            raise RuntimeError("notify exploded")

        worker = DownloadWorker(settings, notify_fn=boom)
        assert (
            worker._apply_status(
                job_id, {"status": "complete", "completed": 1000, "total": 1000}
            )
            is True
        )
        session = open_session(settings)
        try:
            job = session.get(DownloadJob, job_id)
            assert str(job.status) == "DownloadJobStatus.COMPLETE" or (
                getattr(job.status, "value", job.status) == "complete"
            )
        finally:
            session.close()
    finally:
        reset_engine()


# --------------------------------------------------- async bounded dispatch


def test_schedule_disabled_env_schedules_nothing(monkeypatch):
    monkeypatch.setenv("CIRCLEFLIX_NOTIFICATIONS", "0")
    assert schedule_download_complete("Mr. Robot", "S01E02") is None


def test_schedule_slow_notify_returns_promptly_and_delivers(tmp_path):
    settings = Settings(db_path=tmp_path / "test.db", library_path=tmp_path / "library")
    init_db(settings)
    delivered: list[tuple[str | None, str | None]] = []

    def slow_sink(title, code):
        time.sleep(0.5)
        delivered.append((title, code))
        return True

    worker = DownloadWorker(settings, notify_fn=slow_sink)
    try:
        job_id = _seed_active_job(settings)

        async def scenario():
            started = time.monotonic()
            assert (
                worker._apply_status(
                    job_id,
                    {"status": "complete", "completed": 1000, "total": 1000},
                )
                is True
            )
            # The completion call itself must not wait for the slow sink.
            assert time.monotonic() - started < 0.2
            await asyncio.sleep(0.8)
            # Exactly once, with the transition payload, despite async.
            assert delivered == [("Mr. Robot", "S01E02")]

        asyncio.run(scenario())
    finally:
        reset_engine()


def test_schedule_hanging_notify_times_out_bounded(tmp_path, caplog):
    settings = Settings(db_path=tmp_path / "test.db", library_path=tmp_path / "library")
    init_db(settings)
    started: list[tuple[str | None, str | None]] = []

    def hanging_sink(title, code):
        started.append((title, code))
        time.sleep(1.0)
        return True

    worker = DownloadWorker(settings, notify_fn=hanging_sink, notify_timeout=0.2)
    try:
        job_id = _seed_active_job(settings)

        async def scenario():
            t0 = time.monotonic()
            assert (
                worker._apply_status(
                    job_id,
                    {"status": "complete", "completed": 1000, "total": 1000},
                )
                is True
            )
            assert time.monotonic() - t0 < 0.2
            await asyncio.sleep(0.5)

        with caplog.at_level("WARNING"):
            asyncio.run(scenario())
        assert started == [("Mr. Robot", "S01E02")]
        assert "timed out" in caplog.text
    finally:
        reset_engine()


def test_schedule_task_result_false_on_timeout():
    async def scenario():
        def hanging(title, code):
            time.sleep(1.0)
            return True

        task = schedule_download_complete(
            "Mr. Robot", "S01E02", notify_fn=hanging, timeout=0.2
        )
        assert task is not None
        t0 = time.monotonic()
        result = await task
        assert result is False
        assert time.monotonic() - t0 < 0.6

    asyncio.run(scenario())
