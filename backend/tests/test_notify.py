"""Download-complete notifications: platform dispatch, env opt-out,
exception swallowing, and the worker completion hook (exactly once)."""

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
from app.notify import completion_message, notify_download_complete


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
        assert calls == [("Mr. Robot", "S01E02")]
        # Second poll: job is no longer active, hook must not fire again.
        assert worker._apply_status(job_id, complete) is True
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
