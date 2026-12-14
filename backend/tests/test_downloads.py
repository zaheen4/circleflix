"""Download manager (aria2c worker, guardrail, SSE progress).

Offline only: aria2 JSON-RPC is faked with httpx.MockTransport and the
aria2c process spawn is faked with a recording process factory. No real
aria2c binary is required (it is absent on this machine).
"""

import asyncio
import json
import time
from contextlib import contextmanager
from pathlib import Path
from types import SimpleNamespace

import httpx
import pytest
from fastapi.testclient import TestClient

from app.config import Settings
from app.db import init_db, open_session, reset_engine
from app.downloads.aria2_client import Aria2Client, Aria2Unavailable
from app.downloads.worker import (
    DownloadWorker,
    InsufficientSpaceError,
    dest_path_for,
    read_battery,
)
from app.main import create_app
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Title,
    TitleKind,
)

GB = 10**9


# --------------------------------------------------------------------- fakes


def _entry(status, completed=0, total=1000, speed=0, error=None):
    return {
        "status": status,
        "completed": completed,
        "total": total,
        "speed": speed,
        "error": error,
    }


ACTIVE_SCRIPT = [_entry("active", completed=400, total=1000, speed=123)] * 50
COMPLETE_SCRIPT = [
    _entry("active", completed=400, total=1000, speed=123),
    _entry("complete", completed=1000, total=1000),
]


class FakeAria2:
    """Stateful fake aria2 JSON-RPC server behind httpx.MockTransport."""

    def __init__(self, default_script=None):
        self.default_script = (
            default_script if default_script is not None else COMPLETE_SCRIPT
        )
        self.next_script = None
        self.downloads = {}  # gid -> state
        self.added = {}  # gid -> {"url":..., "options": {...}}
        self.calls = []
        self.pause_calls = []
        self.pause_all_calls = 0
        self.unpause_all_calls = 0
        self.unpause_calls = []
        self.global_option_calls = []
        self.shutdown_calls = 0
        self._counter = 0

    def handle(self, request: httpx.Request) -> httpx.Response:
        payload = json.loads(request.content.decode() or "{}")
        method = payload.get("method", "")
        params = payload.get("params") or []
        self.calls.append(method)

        def ok(result):
            return httpx.Response(
                200, json={"jsonrpc": "2.0", "id": payload.get("id"), "result": result}
            )

        if method == "aria2.getVersion":
            return ok({"version": "1.37.0"})
        if method == "aria2.addUri":
            self._counter += 1
            gid = f"fake-gid-{self._counter}"
            urls = params[0] if params else []
            options = params[1] if len(params) > 1 else {}
            script = (
                self.next_script
                if self.next_script is not None
                else self.default_script
            )
            self.next_script = None
            self.downloads[gid] = {
                "script": list(script),
                "index": 0,
                "paused": False,
                "removed": False,
                "last": _entry("active"),
            }
            self.added[gid] = {"url": urls[0] if urls else None, "options": options}
            return ok(gid)
        if method == "aria2.tellStatus":
            gid = params[0] if params else ""
            state = self.downloads.get(gid)
            if state is None:
                return httpx.Response(
                    200,
                    json={
                        "jsonrpc": "2.0",
                        "id": payload.get("id"),
                        "error": {"code": 1, "message": f"GID {gid} is not found"},
                    },
                )
            if state["removed"]:
                entry = dict(state["last"], status="removed")
            elif state["paused"]:
                entry = dict(state["last"], status="paused", speed=0)
            else:
                if state["index"] < len(state["script"]):
                    entry = state["script"][state["index"]]
                    state["index"] += 1
                else:
                    entry = state["script"][-1] if state["script"] else state["last"]
                state["last"] = entry
            return ok(
                {
                    "status": entry["status"],
                    "completedLength": str(entry["completed"]),
                    "totalLength": str(entry["total"]),
                    "downloadSpeed": str(entry["speed"]),
                    "errorMessage": entry["error"],
                }
            )
        if method == "aria2.pauseAll":
            self.pause_all_calls += 1
            for state in self.downloads.values():
                state["paused"] = True
            return ok("OK")
        if method == "aria2.unpauseAll":
            self.unpause_all_calls += 1
            for state in self.downloads.values():
                state["paused"] = False
            return ok("OK")
        if method == "aria2.pause":
            self.pause_calls.append(params[0])
            self.downloads[params[0]]["paused"] = True
            return ok("OK")
        if method == "aria2.unpause":
            self.unpause_calls.append(params[0])
            self.downloads[params[0]]["paused"] = False
            return ok("OK")
        if method == "aria2.remove":
            self.downloads[params[0]]["removed"] = True
            return ok(params[0])
        if method == "aria2.changeGlobalOption":
            self.global_option_calls.append(dict(params[0]) if params else {})
            return ok("OK")
        if method == "aria2.shutdown":
            self.shutdown_calls += 1
            return ok("OK")
        return httpx.Response(
            200,
            json={
                "jsonrpc": "2.0",
                "id": payload.get("id"),
                "error": {"code": -32601, "message": f"Method not found: {method}"},
            },
        )


class FakeProcess:
    def __init__(self, argv):
        self.argv = list(argv)
        self.terminated = False
        self.killed = False

    def terminate(self):
        self.terminated = True

    def kill(self):
        self.killed = True

    async def wait(self):
        return 0


class ProcessRecorder:
    def __init__(self):
        self.procs = []

    def __call__(self, argv):
        proc = FakeProcess(argv)
        self.procs.append(proc)
        return proc


# ------------------------------------------------------------------ seeding


def _seed(
    settings,
    *,
    kind="tv",
    name="Mr. Robot",
    year=2015,
    filename="ep.mkv",
    size=1000,
    status=EpisodeStatus.AVAILABLE,
    season=1,
    file_url="http://ftp6.example/ep.mkv",
    number=1,
    episode_name="Episode 1",
    poster_relpath=None,
    thumb_relpath=None,
):
    session = open_session(settings)
    try:
        title = Title(
            kind=TitleKind.TV if kind == "tv" else TitleKind.MOVIE,
            name=name,
            year=year,
            poster_relpath=poster_relpath,
        )
        session.add(title)
        session.flush()
        episode = Episode(
            title_id=title.id,
            season_number=season,
            number=number,
            name=episode_name,
            filename=filename,
            file_url=file_url,
            size_bytes=size,
            status=status,
            thumb_relpath=thumb_relpath,
        )
        session.add(episode)
        session.commit()
        return title.id, episode.id
    finally:
        session.close()


def _seed_job(
    settings,
    episode_id,
    title_id,
    url="http://ftp6.example/ep.mkv",
    dest_path="/tmp/library/TV/X/ep.mkv",
    status=DownloadJobStatus.QUEUED,
):
    session = open_session(settings)
    try:
        job = DownloadJob(
            episode_id=episode_id,
            title_id=title_id,
            url=url,
            dest_path=dest_path,
            status=status,
            total_bytes=1000,
        )
        session.add(job)
        session.commit()
        return job.id
    finally:
        session.close()


@contextmanager
def _harness(
    tmp_path,
    server=None,
    *,
    battery=(90, False),
    free=10**15,
    aria2_client=None,
    pause_on_low=True,
):
    server = server if server is not None else FakeAria2()
    recorder = ProcessRecorder()
    settings = Settings(
        db_path=tmp_path / "test.db",
        library_path=tmp_path / "library",
        pause_on_low_battery=pause_on_low,
    )
    init_db(settings)
    app = create_app(settings)
    rpc = aria2_client or Aria2Client(
        aria2c_path="aria2c",
        process_factory=recorder,
        transport=httpx.MockTransport(server.handle),
    )
    battery_state = {"value": battery}
    free_state = {"value": free}
    worker = DownloadWorker(
        settings,
        client=rpc,
        battery_reader=lambda: battery_state["value"],
        disk_usage_fn=lambda path: SimpleNamespace(free=free_state["value"]),
        poll_interval=0.01,
        limits_path=tmp_path / "download-limits.json",
    )
    app.state.download_worker = worker
    try:
        with TestClient(app) as client:
            yield SimpleNamespace(
                client=client,
                app=app,
                worker=worker,
                settings=settings,
                server=server,
                recorder=recorder,
                rpc=rpc,
                battery=battery_state,
                free=free_state,
            )
    finally:
        reset_engine()


def _wait_for(predicate, timeout=5.0, interval=0.01):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    raise AssertionError("condition not met within timeout")


def _job_via_api(client, job_id=1):
    jobs = client.get("/api/downloads").json()
    for job in jobs:
        if job["id"] == job_id:
            return job
    raise AssertionError(f"job {job_id} not listed: {jobs}")


def _wait_job_status(client, job_id, *statuses, timeout=5.0):
    return _wait_for(
        lambda: (lambda j: j if j["status"] in statuses else None)(
            _job_via_api(client, job_id)
        ),
        timeout=timeout,
    )


# ------------------------------------------------------------ aria2 client


def test_aria2_client_argv_and_rpc_lifecycle():
    server = FakeAria2()
    recorder = ProcessRecorder()
    rpc = Aria2Client(
        aria2c_path="aria2c",
        process_factory=recorder,
        transport=httpx.MockTransport(server.handle),
    )

    async def scenario():
        await rpc.start()
        assert rpc.running
        argv = recorder.procs[0].argv
        assert argv[0] == "aria2c"
        assert "--enable-rpc" in argv
        assert "--rpc-listen-all=false" in argv  # real aria2 1.37 spelling
        assert "-x8" in argv and "-s8" in argv
        assert "--max-connection-per-server=8" in argv
        assert "--continue=true" in argv
        assert any(a.startswith("--rpc-listen-port=") for a in argv)
        assert rpc.rpc_url.startswith("http://127.0.0.1:")
        assert not any(a.startswith("--dir=") for a in argv)

        gid = await rpc.add_uri("http://x/ep.mkv", "/tmp/dest", "ep.mkv")
        assert gid == "fake-gid-1"
        assert server.added[gid]["options"] == {"dir": "/tmp/dest", "out": "ep.mkv"}
        status = await rpc.status(gid)
        assert status["status"] == "active"
        assert status["completed"] == 400
        assert status["total"] == 1000
        assert status["downloadSpeed"] == 123
        await rpc.pause(gid)
        assert (await rpc.status(gid))["status"] == "paused"
        await rpc.unpause(gid)
        await rpc.remove(gid)
        await rpc.stop()
        assert not rpc.running
        assert recorder.procs[0].terminated
        await rpc.stop()  # idempotent

    asyncio.run(scenario())
    assert server.shutdown_calls == 1


def test_aria2_client_missing_binary_raises(monkeypatch):
    monkeypatch.setattr("shutil.which", lambda name: None)
    rpc = Aria2Client()
    with pytest.raises(Aria2Unavailable, match="aria2c is not installed"):
        asyncio.run(rpc.start())


def test_settings_download_defaults():
    settings = Settings()
    assert settings.pause_on_low_battery is True
    assert settings.aria2c_path is None


# -------------------------------------------------------------- guardrail


def test_guardrail_rejects_130gb_on_90gb_free_with_both_numbers(tmp_path):
    with _harness(tmp_path, free=90 * GB) as h:
        _title_id, episode_id = _seed(h.settings, size=130 * GB)
        r = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        assert r.status_code == 409, r.text
        detail = r.json()["detail"]
        assert str(130 * GB) in detail
        assert str(90 * GB) in detail
        assert h.client.get("/api/downloads").json() == []  # nothing created


def test_guardrail_insufficient_space_error_carries_numbers(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    with pytest.raises(InsufficientSpaceError) as excinfo:
        DownloadWorker.assert_fits(
            130 * GB,
            settings.library_path,
            disk_usage_fn=lambda p: SimpleNamespace(free=90 * GB),
        )
    assert excinfo.value.needed == 130 * GB
    assert excinfo.value.free == 90 * GB


def test_unknown_size_skips_guardrail_and_estimates_null(tmp_path):
    with _harness(tmp_path, free=1) as h:  # 1 byte free: known sizes would fail
        _t, episode_id = _seed(h.settings, size=None)
        r = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        assert r.status_code == 201, r.text
        body = r.json()
        assert body["estimated_bytes"] is None
        assert body["free_bytes"] == 1
        assert len(body["jobs"]) == 1
        assert body["jobs"][0]["total_bytes"] is None


def test_guardrail_mixed_known_oversized_plus_unknown_rejected(tmp_path):
    """Known bytes alone overfill the disk -> 409 even when
    another queued episode's size is unknown (unknown bytes are skipped,
    known bytes are not)."""
    with _harness(tmp_path, free=90 * GB) as h:
        _t1, known_id = _seed(h.settings, size=130 * GB, filename="big.mkv")
        _t2, unknown_id = _seed(h.settings, size=None, filename="mystery.mkv")
        r = h.client.post(
            "/api/downloads", json={"episode_ids": [known_id, unknown_id]}
        )
        assert r.status_code == 409, r.text
        detail = r.json()["detail"]
        assert str(130 * GB) in detail
        assert str(90 * GB) in detail
        assert h.client.get("/api/downloads").json() == []  # no jobs created


def test_guardrail_mixed_known_fits_plus_unknown_201_estimated_null(tmp_path):
    """Counterpart: known bytes fit -> 201, estimated_bytes null."""
    with _harness(tmp_path, free=2000) as h:
        _t1, known_id = _seed(h.settings, size=1000, filename="known.mkv")
        _t2, unknown_id = _seed(h.settings, size=None, filename="mystery.mkv")
        r = h.client.post(
            "/api/downloads", json={"episode_ids": [known_id, unknown_id]}
        )
        assert r.status_code == 201, r.text
        body = r.json()
        assert body["estimated_bytes"] is None
        assert body["free_bytes"] == 2000
        assert len(body["jobs"]) == 2


# ------------------------------------------------------------- dest layout


def test_dest_path_tv_movie_year_and_sanitize(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    title = Title(kind=TitleKind.TV, name='Bad: Name? "x"*', year=2015)
    episode = Episode(season_number=3, filename="ep.mkv")
    path = dest_path_for(settings.library_path, title, episode)
    assert (
        path
        == tmp_path
        / "library"
        / "TV"
        / "Bad_ Name_ _x__ (2015)"
        / "Season 03"
        / "ep.mkv"
    )

    movie = Title(kind=TitleKind.MOVIE, name="Some Movie...", year=None)
    movie_ep = Episode(season_number=1, filename="movie.mkv")
    path2 = dest_path_for(settings.library_path, movie, movie_ep)
    # trailing dots stripped from the name component; year omitted when None
    assert path2 == tmp_path / "library" / "Movies" / "Some Movie" / "movie.mkv"


# ------------------------------------------------------- worker lifecycle


def test_worker_enqueue_active_complete_persists_and_stops_when_idle(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings, filename="show.s01e01.mkv")
        expected_dest = str(
            tmp_path
            / "library"
            / "TV"
            / "Mr. Robot (2015)"
            / "Season 01"
            / "show.s01e01.mkv"
        )
        job_id = _seed_job(settings, episode_id, title_id, dest_path=expected_dest)

        server = FakeAria2()
        recorder = ProcessRecorder()
        rpc = Aria2Client(
            aria2c_path="aria2c",
            process_factory=recorder,
            transport=httpx.MockTransport(server.handle),
        )
        worker = DownloadWorker(
            settings,
            client=rpc,
            poll_interval=0.01,
            disk_usage_fn=lambda p: SimpleNamespace(free=10**15),
            battery_reader=lambda: (90, False),
            limits_path=tmp_path / "download-limits.json",
        )

        async def scenario():
            snapshots = []
            queue = worker.subscribe()
            await worker.start()
            await worker.enqueue([job_id])
            assert not worker.is_idle
            deadline = asyncio.get_running_loop().time() + 5
            while asyncio.get_running_loop().time() < deadline:
                with open_session(settings) as s:
                    job = s.get(DownloadJob, job_id)
                    if job.status == DownloadJobStatus.COMPLETE:
                        break
                await asyncio.sleep(0.01)
            else:
                raise AssertionError("job never completed")
            # drain broadcast queue without blocking long
            while True:
                try:
                    snapshots.append(queue.get_nowait())
                except asyncio.QueueEmpty:
                    break
            worker.unsubscribe(queue)
            await asyncio.sleep(0.05)  # let stop-when-idle run
            assert worker.is_idle
            assert not rpc.running
            await worker.stop()
            return snapshots

        snapshots = asyncio.run(scenario())

        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert job.status == DownloadJobStatus.COMPLETE
            assert job.bytes_downloaded == 1000
            assert job.total_bytes == 1000
            assert job.download_speed_bps == 0
            assert job.dest_path == expected_dest
            assert job.error is None
            episode = s.get(Episode, episode_id)
            assert episode.status == EpisodeStatus.DOWNLOADED

        statuses = [j["status"] for snap in snapshots for j in snap]
        assert "active" in statuses and "complete" in statuses
        # broadcasts use DB/API field names only, never aria2 names
        flat = json.dumps(snapshots)
        assert "completedLength" not in flat and "downloadSpeed" not in flat

        gid = next(iter(server.added))
        assert server.added[gid]["options"]["max-connection-per-server"] == "8"
        assert server.added[gid]["options"]["out"] == "show.s01e01.mkv"
        assert server.added[gid]["options"]["dir"] == str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01"
        )
        assert recorder.procs[0].terminated
        assert server.shutdown_calls >= 1
    finally:
        reset_engine()


def test_worker_error_returns_episode_to_available(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings)
        job_id = _seed_job(settings, episode_id, title_id)
        server = FakeAria2(
            default_script=[
                _entry(
                    "error",
                    completed=10,
                    total=1000,
                    error="HTTP 404 Not Found: file not found",
                )
            ]
        )
        rpc = Aria2Client(
            aria2c_path="aria2c",
            process_factory=ProcessRecorder(),
            transport=httpx.MockTransport(server.handle),
        )
        worker = DownloadWorker(
            settings,
            client=rpc,
            poll_interval=0.01,
            disk_usage_fn=lambda p: SimpleNamespace(free=10**15),
            battery_reader=lambda: (90, False),
            limits_path=tmp_path / "download-limits.json",
        )

        async def scenario():
            await worker.start()
            await worker.enqueue([job_id])
            deadline = asyncio.get_running_loop().time() + 5
            while asyncio.get_running_loop().time() < deadline:
                with open_session(settings) as s:
                    if s.get(DownloadJob, job_id).status == DownloadJobStatus.ERROR:
                        return
                await asyncio.sleep(0.01)
            raise AssertionError("job never errored")

        async def run():
            try:
                await scenario()
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert job.status == DownloadJobStatus.ERROR
            assert "404" in job.error
            assert job.attempts == 0 and job.retry_at is None  # non-retryable: terminal
            assert s.get(Episode, episode_id).status == EpisodeStatus.AVAILABLE
    finally:
        reset_engine()


def test_worker_rechecks_guardrail_and_pauses_when_no_longer_fits(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings, size=500 * GB)
        job_id = _seed_job(settings, episode_id, title_id)
        server = FakeAria2()
        rpc = Aria2Client(
            aria2c_path="aria2c",
            process_factory=ProcessRecorder(),
            transport=httpx.MockTransport(server.handle),
        )
        worker = DownloadWorker(
            settings,
            client=rpc,
            poll_interval=0.01,
            disk_usage_fn=lambda p: SimpleNamespace(free=90 * GB),
            battery_reader=lambda: (90, False),
            limits_path=tmp_path / "download-limits.json",
        )

        async def run():
            await worker.start()
            try:
                await worker.enqueue([job_id])
                deadline = asyncio.get_running_loop().time() + 5
                while asyncio.get_running_loop().time() < deadline:
                    with open_session(settings) as s:
                        if (
                            s.get(DownloadJob, job_id).status
                            == DownloadJobStatus.PAUSED
                        ):
                            return
                    await asyncio.sleep(0.01)
                raise AssertionError("job never paused by guardrail")
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert str(500 * GB) in job.error
            assert str(90 * GB) in job.error
        assert server.added == {}  # never started
    finally:
        reset_engine()


def test_battery_low_blocks_start_until_next_job_event(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings)
        job_id = _seed_job(settings, episode_id, title_id)
        server = FakeAria2()
        rpc = Aria2Client(
            aria2c_path="aria2c",
            process_factory=ProcessRecorder(),
            transport=httpx.MockTransport(server.handle),
        )
        battery = {"value": (20, True)}  # <30% and discharging
        worker = DownloadWorker(
            settings,
            client=rpc,
            poll_interval=0.01,
            disk_usage_fn=lambda p: SimpleNamespace(free=10**15),
            battery_reader=lambda: battery["value"],
            limits_path=tmp_path / "download-limits.json",
        )

        async def run():
            await worker.start()
            try:
                await worker.enqueue([job_id])
                await asyncio.sleep(0.2)
                with open_session(settings) as s:
                    assert s.get(DownloadJob, job_id).status == DownloadJobStatus.QUEUED
                assert server.added == {}
                assert worker.is_idle  # deferred-only counts as idle
                assert not rpc.running

                battery["value"] = (80, True)  # charged again
                await worker.enqueue([])  # next job event re-checks
                deadline = asyncio.get_running_loop().time() + 5
                while asyncio.get_running_loop().time() < deadline:
                    with open_session(settings) as s:
                        if (
                            s.get(DownloadJob, job_id).status
                            == DownloadJobStatus.COMPLETE
                        ):
                            return
                    await asyncio.sleep(0.01)
                raise AssertionError("job never completed after recharge")
            finally:
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


def test_read_battery_missing_returns_none(tmp_path):
    capacity, discharging = read_battery(root=tmp_path / "nope")
    assert capacity is None and discharging is False


# ---------------------------------------------------------------- API flow


def test_api_create_dedupes_skips_downloaded_and_completes(tmp_path):
    with _harness(tmp_path) as h:
        _t, episode_id = _seed(h.settings)
        _t2, downloaded_id = _seed(
            h.settings, filename="done.mkv", status=EpisodeStatus.DOWNLOADED
        )
        r = h.client.post(
            "/api/downloads",
            json={"episode_ids": [episode_id, episode_id, downloaded_id]},
        )
        assert r.status_code == 201, r.text
        body = r.json()
        assert len(body["jobs"]) == 1  # deduped; downloaded skipped
        assert body["estimated_bytes"] == 1000
        assert body["free_bytes"] == 10**15
        job = body["jobs"][0]
        assert set(job) == {
            "id",
            "episode_id",
            "title_id",
            "status",
            "dest_path",
            "bytes_downloaded",
            "total_bytes",
            "download_speed_bps",
            "error",
            "priority",
            "queue_position",
            "attempts",
            "retry_at",
            "created_at",
            "updated_at",
            "title_name",
            "episode_code",
            "episode_name",
            "thumb_relpath",
        }
        assert (
            Path(job["dest_path"])
            .as_posix()
            .endswith("library/TV/Mr. Robot (2015)/Season 01/ep.mkv")
        )
        done = _wait_job_status(h.client, job["id"], "complete")
        assert done["bytes_downloaded"] == 1000

        # Second POST for the now-downloading/downloaded episode creates none.
        r2 = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        assert r2.status_code == 201 and r2.json()["jobs"] == []

        detail = h.client.get(f"/api/titles/{_t}").json()
        assert detail["episodes"][0]["status"] == "downloaded"

        assert (
            h.client.post("/api/downloads", json={"episode_ids": [99999]}).status_code
            == 404
        )


def test_api_pause_resume_cancel(tmp_path):
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        _t, episode_id = _seed(h.settings)
        created = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        assert created.status_code == 201, created.text
        job_id = created.json()["jobs"][0]["id"]
        active = _wait_for(
            lambda: (
                j
                if (j := _job_via_api(h.client, job_id))["status"] == "active"
                and j["download_speed_bps"] == 123
                else None
            )
        )

        r = h.client.post(f"/api/downloads/{job_id}/pause")
        assert r.status_code == 200, r.text
        assert r.json()["status"] == "paused"

        r = h.client.post(f"/api/downloads/{job_id}/resume")
        assert r.status_code == 200, r.text
        assert r.json()["status"] in ("queued", "active", "paused")
        _wait_job_status(h.client, job_id, "active")

        r = h.client.post(f"/api/downloads/{job_id}/cancel")
        assert r.status_code == 200, r.text
        assert r.json()["status"] == "error"
        assert "cancel" in r.json()["error"].lower()
        detail = h.client.get(f"/api/titles/{_t}").json()
        assert detail["episodes"][0]["status"] == "available"

        assert h.client.post("/api/downloads/99999/pause").status_code == 404


def test_api_resume_unpauses_live_gid_without_new_adduri(tmp_path):
    """Resuming a paused job whose gid is still live in a running
    aria2 must unpause THAT gid (no second addUri, no orphan, one poller).
    A second active job keeps aria2 running so stop-when-idle cannot fire."""
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        r = h.client.put("/api/downloads/limits", json={"max_concurrent_downloads": 2})
        assert r.status_code == 200, r.text
        _t1, ep1 = _seed(h.settings, filename="one.mkv")
        _t2, ep2 = _seed(h.settings, filename="two.mkv")
        created = h.client.post("/api/downloads", json={"episode_ids": [ep1, ep2]})
        assert created.status_code == 201, created.text
        job1, job2 = created.json()["jobs"][0]["id"], created.json()["jobs"][1]["id"]

        def both_active():
            jobs = {j["id"]: j for j in h.client.get("/api/downloads").json()}
            if jobs[job1]["status"] == jobs[job2]["status"] == "active":
                return jobs
            return None

        _wait_for(both_active)
        with open_session(h.settings) as s:
            gid2 = s.get(DownloadJob, job2).aria2_gid
        assert gid2

        r = h.client.post(f"/api/downloads/{job2}/pause")
        assert r.status_code == 200 and r.json()["status"] == "paused", r.text
        time.sleep(0.2)  # let job2's poller exit; job1 keeps aria2 alive
        assert h.rpc.running

        server.unpause_calls.clear()
        added_before = len(server.added)
        r = h.client.post(f"/api/downloads/{job2}/resume")
        assert r.status_code == 200, r.text
        assert r.json()["status"] == "active", r.text
        assert r.json()["id"] == job2
        assert server.unpause_calls == [gid2]  # original gid unpaused
        assert len(server.added) == added_before  # no second addUri

        with open_session(h.settings) as s:
            assert s.get(DownloadJob, job2).aria2_gid == gid2  # gid unchanged

        # Exactly one poller per job; job2 transitions sanely back to active
        # with progress/speed applied by its poller.
        assert set(h.worker._poll_tasks) == {job1, job2}
        resumed = _wait_for(
            lambda: (
                j
                if (j := _job_via_api(h.client, job2))["status"] == "active"
                and j["download_speed_bps"] == 123
                and j["bytes_downloaded"] == 400
                else None
            )
        )
        assert resumed["bytes_downloaded"] == 400


def test_api_resume_with_no_free_slot_queues_until_active_completes(tmp_path):
    """Resume gate: with max_concurrent=1 and the slot taken, resuming a
    paused job whose gid is still live must NOT direct-unpause it — aria2
    would internally queue the gid ("waiting") while the DB row says
    active (speed 0 forever: the dead-Resume limbo). The job must land in
    QUEUED and start only after the active job completes, via the
    scheduler's live-gid unpause (still no second addUri)."""
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        r = h.client.put("/api/downloads/limits", json={"max_concurrent_downloads": 2})
        assert r.status_code == 200, r.text
        _t1, ep1 = _seed(h.settings, filename="one.mkv")
        _t2, ep2 = _seed(h.settings, filename="two.mkv")
        created = h.client.post("/api/downloads", json={"episode_ids": [ep1, ep2]})
        assert created.status_code == 201, created.text
        job1, job2 = created.json()["jobs"][0]["id"], created.json()["jobs"][1]["id"]

        def both_active():
            jobs = {j["id"]: j for j in h.client.get("/api/downloads").json()}
            if jobs[job1]["status"] == jobs[job2]["status"] == "active":
                return jobs
            return None

        _wait_for(both_active)
        with open_session(h.settings) as s:
            gid1 = s.get(DownloadJob, job1).aria2_gid
            gid2 = s.get(DownloadJob, job2).aria2_gid
        assert gid1 and gid2

        r = h.client.post(f"/api/downloads/{job2}/pause")
        assert r.status_code == 200 and r.json()["status"] == "paused", r.text
        time.sleep(0.2)  # job2's poller exits; job1 keeps aria2 alive
        assert h.rpc.running

        # Shrink to a single slot, now held by job1.
        r = h.client.put("/api/downloads/limits", json={"max_concurrent_downloads": 1})
        assert r.status_code == 200, r.text

        server.unpause_calls.clear()
        added_before = len(server.added)
        r = h.client.post(f"/api/downloads/{job2}/resume")
        assert r.status_code == 200, r.text
        assert r.json()["status"] == "queued", r.text
        assert r.json()["queue_position"] == 1, r.text
        assert server.unpause_calls == []  # fast-path NOT taken
        assert len(server.added) == added_before
        assert server.downloads[gid2]["paused"]  # gid still paused in aria2

        # Stays queued (never DB-active/aria2-waiting) while job1 holds the slot.
        time.sleep(0.3)
        assert _job_via_api(h.client, job2)["status"] == "queued"
        assert server.unpause_calls == []

        # Drive job1 to completion; the scheduler then starts job2 by
        # unpausing its still-live gid — no second addUri, same gid.
        server.downloads[gid1]["script"] = [
            _entry("complete", completed=1000, total=1000)
        ]
        server.downloads[gid1]["index"] = 0
        _wait_job_status(h.client, job1, "complete")
        started = _wait_for(
            lambda: (
                j
                if (j := _job_via_api(h.client, job2))["status"] == "active"
                and j["download_speed_bps"] == 123
                and j["bytes_downloaded"] == 400
                else None
            )
        )
        assert started["status"] == "active"
        assert server.unpause_calls == [gid2]
        assert len(server.added) == added_before
        with open_session(h.settings) as s:
            assert s.get(DownloadJob, job2).aria2_gid == gid2


def test_api_retry_resets_same_job_row_and_completes(tmp_path):
    server = FakeAria2(
        default_script=[_entry("error", completed=10, total=1000, error="boom")]
    )
    with _harness(tmp_path, server=server) as h:
        _t, episode_id = _seed(h.settings)
        created = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        job_id = created.json()["jobs"][0]["id"]
        _wait_job_status(h.client, job_id, "error")

        server.next_script = COMPLETE_SCRIPT
        r = h.client.post(f"/api/downloads/{job_id}/retry")
        assert r.status_code == 200, r.text
        assert r.json()["id"] == job_id  # reset existing row, not a new one
        done = _wait_job_status(h.client, job_id, "complete")
        assert done["error"] is None
        assert done["bytes_downloaded"] == 1000

        # Retrying a complete job is a conflict.
        assert h.client.post(f"/api/downloads/{job_id}/retry").status_code == 409


def test_api_active_only_filter(tmp_path):
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        _t, episode_id = _seed(h.settings)
        h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        _wait_job_status(h.client, 1, "active")
        active = h.client.get("/api/downloads?active_only=true").json()
        assert [j["id"] for j in active] == [1]
        h.client.post("/api/downloads/1/cancel")
        _wait_job_status(h.client, 1, "error")
        assert h.client.get("/api/downloads?active_only=true").json() == []
        assert len(h.client.get("/api/downloads").json()) == 1


def test_missing_aria2_binary_post_503_but_get_200(tmp_path, monkeypatch):
    monkeypatch.setattr("shutil.which", lambda name: None)
    with _harness(tmp_path, aria2_client=Aria2Client()) as h:
        assert h.client.get("/api/downloads").status_code == 200
        assert h.client.get("/api/downloads").json() == []
        _t, episode_id = _seed(h.settings)
        r = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        assert r.status_code == 503, r.text
        assert "aria2c is not installed" in r.json()["detail"]
        assert h.client.get("/api/downloads").json() == []  # no rows created


def test_sse_stream_emits_initial_snapshot(tmp_path):
    with _harness(tmp_path) as h:
        _t, episode_id = _seed(h.settings)
        h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        with h.client.stream("GET", "/api/downloads/stream") as resp:
            assert resp.status_code == 200
            assert resp.headers["content-type"].startswith("text/event-stream")
            lines = resp.iter_lines()
            first = next(lines)
            assert first.startswith("data: ")
            payload = json.loads(first[len("data: ") :])
            assert isinstance(payload, list)
            assert payload and payload[0]["episode_id"] == episode_id
            assert payload[0]["title_name"] == "Mr. Robot"
            assert payload[0]["episode_code"] == "S01E01"
            assert payload[0]["episode_name"] == "Episode 1"


def test_worker_subscriber_queue_receives_broadcast(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings)
        _seed_job(settings, episode_id, title_id)
        worker = DownloadWorker(
            settings,
            poll_interval=0.01,
            limits_path=tmp_path / "download-limits.json",
        )
        queue = worker.subscribe()
        worker.broadcast()
        snapshot = queue.get_nowait()
        assert snapshot[0]["status"] == "queued"
        worker.unsubscribe(queue)
        worker.broadcast()  # no subscribers left; must not raise
    finally:
        reset_engine()


# ------------------------------------------------------------- download limits


def test_limits_defaults_on_fresh_worker(tmp_path):
    with _harness(tmp_path) as h:
        r = h.client.get("/api/downloads/limits")
        assert r.status_code == 200, r.text
        assert r.json() == {
            "max_overall_download_limit_kbps": 0,
            "max_concurrent_downloads": 1,
            "connections_per_file": 8,
            "queue_paused": False,
        }


def test_limits_put_persists_and_applies_live(tmp_path):
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        _t, episode_id = _seed(h.settings)
        created = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        assert created.status_code == 201, created.text
        _wait_job_status(h.client, created.json()["jobs"][0]["id"], "active")

        h.server.global_option_calls.clear()
        r = h.client.put(
            "/api/downloads/limits",
            json={"max_overall_download_limit_kbps": 500, "connections_per_file": 4},
        )
        assert r.status_code == 200, r.text
        assert r.json() == {
            "max_overall_download_limit_kbps": 500,
            "max_concurrent_downloads": 1,
            "connections_per_file": 4,
            "queue_paused": False,
        }
        assert h.server.global_option_calls[-1] == {
            "max-overall-download-limit": "500K",
            "max-concurrent-downloads": "1",
        }
        persisted = json.loads((tmp_path / "download-limits.json").read_text())
        assert persisted["max_overall_download_limit_kbps"] == 500
        assert persisted["connections_per_file"] == 4

        # 0 means unlimited and is sent to aria2 as exactly "0".
        r = h.client.put(
            "/api/downloads/limits", json={"max_overall_download_limit_kbps": 0}
        )
        assert r.status_code == 200, r.text
        assert h.server.global_option_calls[-1]["max-overall-download-limit"] == "0"


def test_limits_invalid_values_422(tmp_path):
    with _harness(tmp_path) as h:
        for payload in (
            {"max_overall_download_limit_kbps": -1},
            {"max_concurrent_downloads": 0},
            {"max_concurrent_downloads": 5},
            {"connections_per_file": 0},
            {"connections_per_file": 17},
        ):
            r = h.client.put("/api/downloads/limits", json=payload)
            assert r.status_code == 422, (payload, r.text)


def test_limits_survive_worker_restart_and_corrupt_file_falls_back(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    limits_path = tmp_path / "download-limits.json"

    async def set_limits(worker):
        await worker.update_limits(
            max_overall_download_limit_kbps=250,
            max_concurrent_downloads=3,
            connections_per_file=16,
        )

    w1 = DownloadWorker(settings, limits_path=limits_path)
    asyncio.run(set_limits(w1))

    w2 = DownloadWorker(settings, limits_path=limits_path)
    assert w2.get_limits().to_dict() == {
        "max_overall_download_limit_kbps": 250,
        "max_concurrent_downloads": 3,
        "connections_per_file": 16,
        "queue_paused": False,
    }

    limits_path.write_text("{ not json !!")
    w3 = DownloadWorker(settings, limits_path=limits_path)
    assert w3.get_limits().to_dict() == {
        "max_overall_download_limit_kbps": 0,
        "max_concurrent_downloads": 1,
        "connections_per_file": 8,
        "queue_paused": False,
    }


def test_limits_env_defaults(tmp_path):
    settings = Settings(
        db_path=tmp_path / "t.db",
        library_path=tmp_path / "library",
        max_download_kbps=123,
        max_concurrent_downloads=2,
        max_connections_per_file=4,
    )
    worker = DownloadWorker(settings, limits_path=tmp_path / "download-limits.json")
    assert worker.get_limits().to_dict() == {
        "max_overall_download_limit_kbps": 123,
        "max_concurrent_downloads": 2,
        "connections_per_file": 4,
        "queue_paused": False,
    }


def test_concurrency_limit_gates_starts_until_raised(tmp_path):
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        _t1, ep1 = _seed(h.settings, filename="one.mkv")
        _t2, ep2 = _seed(h.settings, filename="two.mkv")
        r = h.client.post("/api/downloads", json={"episode_ids": [ep1, ep2]})
        assert r.status_code == 201, r.text
        _wait_for(lambda: len(server.added) == 1)
        time.sleep(0.2)
        assert len(server.added) == 1  # second job stays queued (limit 1)

        r = h.client.put("/api/downloads/limits", json={"max_concurrent_downloads": 2})
        assert r.status_code == 200, r.text
        _wait_for(lambda: len(server.added) == 2)


# ------- Restart reconciliation, subscriber broadcast, battery-idle regressions


def _make_direct_worker(settings, tmp_path, server, rpc=None, battery=(90, False)):
    rpc = rpc or Aria2Client(
        aria2c_path="aria2c",
        process_factory=ProcessRecorder(),
        transport=httpx.MockTransport(server.handle),
    )
    battery_state = {"value": battery}
    worker = DownloadWorker(
        settings,
        client=rpc,
        poll_interval=0.01,
        disk_usage_fn=lambda p: SimpleNamespace(free=10**15),
        battery_reader=lambda: battery_state["value"],
        limits_path=tmp_path / "download-limits.json",
    )
    return worker, rpc, battery_state


def _set_job_fields(settings, job_id, **fields):
    with open_session(settings) as s:
        job = s.get(DownloadJob, job_id)
        for key, value in fields.items():
            setattr(job, key, value)
        s.commit()


def _job_status_value(settings, job_id):
    with open_session(settings) as s:
        return _status_value_of(s.get(DownloadJob, job_id))


def _status_value_of(job):
    return str(getattr(job.status, "value", job.status)) if job else None


async def _async_wait_for(predicate, timeout=3.0):
    loop = asyncio.get_running_loop()
    deadline = loop.time() + timeout
    while loop.time() < deadline:
        if predicate():
            return True
        await asyncio.sleep(0.01)
    return predicate()


def test_worker_start_reconciles_queued_and_active_jobs(tmp_path):
    """Start() demotes active (clear gid, keep bytes) and enqueues
    both queued and demoted jobs through the normal scheduler."""
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t1, ep1 = _seed(settings, filename="queued.mkv")
        _t2, ep2 = _seed(
            settings, filename="active.mkv", status=EpisodeStatus.DOWNLOADING
        )
        dest1 = str(
            tmp_path
            / "library"
            / "TV"
            / "Mr. Robot (2015)"
            / "Season 01"
            / "queued.mkv"
        )
        dest2 = str(
            tmp_path
            / "library"
            / "TV"
            / "Mr. Robot (2015)"
            / "Season 01"
            / "active.mkv"
        )
        queued_id = _seed_job(settings, ep1, _t1, dest_path=dest1)
        active_id = _seed_job(
            settings, ep2, _t2, dest_path=dest2, status=DownloadJobStatus.ACTIVE
        )
        _set_job_fields(
            settings,
            active_id,
            aria2_gid="dead-gid",
            bytes_downloaded=250,
            download_speed_bps=999,
        )
        server = FakeAria2()
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)

        async def run():
            try:
                await worker.start()
                # No await since create_task: scheduler has not run yet, so
                # the demotion itself is observable.
                with open_session(settings) as s:
                    demoted = s.get(DownloadJob, active_id)
                    assert demoted.status == DownloadJobStatus.QUEUED
                    assert demoted.aria2_gid is None
                    assert demoted.bytes_downloaded == 250  # counters kept
                ok = await _async_wait_for(
                    lambda: (
                        len(server.added) == 2
                        and all(
                            _job_status_value(settings, j) == "complete"
                            for j in (queued_id, active_id)
                        )
                    )
                )
                assert ok, "reconciled jobs never completed"
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            for jid in (queued_id, active_id):
                job = s.get(DownloadJob, jid)
                assert job.status == DownloadJobStatus.COMPLETE
                assert job.aria2_gid and job.aria2_gid != "dead-gid"
    finally:
        reset_engine()


def test_resume_active_job_without_poller_requeues_and_completes(tmp_path):
    """Resume on an active row with no live poller must not no-op."""
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, ep = _seed(settings, status=EpisodeStatus.DOWNLOADING)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(
            settings, ep, _t, dest_path=dest, status=DownloadJobStatus.ACTIVE
        )
        _set_job_fields(settings, job_id, aria2_gid="dead-gid", bytes_downloaded=250)
        server = FakeAria2()
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)

        async def run():
            try:
                await worker.start()  # DB still empty: nothing to reconcile
                # Seed the orphaned active row AFTER start (poller died /
                # restart state), then resume it.
                out = await worker.resume_job(job_id)
                assert out.status in ("queued", "active")
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete"
                )
                assert ok, "resumed orphaned active job never completed"
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert job.status == DownloadJobStatus.COMPLETE
            assert job.aria2_gid != "dead-gid"
    finally:
        reset_engine()


def test_worker_start_sweep_recovers_orphans_added_after_start(tmp_path):
    """Start() on an already-running worker sweeps
    untracked queued/active orphans without duplicating tracked jobs."""
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        server = FakeAria2()
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)
        holder = {}

        async def run():
            try:
                await worker.start()  # empty DB: nothing to reconcile
                # Orphan rows appear after start (restart leftovers):
                _t, ep = _seed(settings, status=EpisodeStatus.DOWNLOADING)
                dest = str(
                    tmp_path
                    / "library"
                    / "TV"
                    / "Mr. Robot (2015)"
                    / "Season 01"
                    / "ep.mkv"
                )
                job_id = _seed_job(
                    settings, ep, _t, dest_path=dest, status=DownloadJobStatus.ACTIVE
                )
                _set_job_fields(
                    settings, job_id, aria2_gid="dead-gid", bytes_downloaded=250
                )
                holder["job_id"] = job_id
                await worker.start()  # sweep on the running worker
                await worker.start()  # idempotent: no duplicate addUri
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete"
                )
                assert ok, "orphaned active job never completed after start sweep"
                assert len(server.added) == 1
            finally:
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


def test_worker_poll_apply_status_exception_recovers_next_tick(tmp_path):
    """A transient _apply_status exception logs and polling
    continues (job completes) instead of wedging in active forever."""
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, ep = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, ep, _t, dest_path=dest)
        server = FakeAria2()
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)
        original_apply = worker._apply_status
        calls = {"n": 0}

        def flaky_apply(jid, st):
            calls["n"] += 1
            if calls["n"] == 1:
                raise RuntimeError("transient DB boom")
            return original_apply(jid, st)

        worker._apply_status = flaky_apply

        async def run():
            try:
                await worker.start()
                await worker.enqueue([job_id])
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete",
                    timeout=3.0,
                )
                assert ok, f"job wedged after poll exception (calls={calls['n']})"
                assert calls["n"] >= 2  # retried after the transient failure
            finally:
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


def test_poll_broadcasts_only_on_snapshot_change(tmp_path):
    """Unchanged tellStatus across polls -> no broadcast; changed
    bytes -> broadcast."""
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, ep = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, ep, _t, dest_path=dest)
        server = FakeAria2(default_script=ACTIVE_SCRIPT)
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)

        async def run():
            queue = worker.subscribe()
            try:
                await worker.start()
                await worker.enqueue([job_id])

                def _at_active_snapshot():
                    with open_session(settings) as s:
                        j = s.get(DownloadJob, job_id)
                        return (
                            j is not None
                            and j.bytes_downloaded == 400
                            and j.download_speed_bps == 123
                        )

                ok = await _async_wait_for(_at_active_snapshot)
                assert ok
                while not queue.empty():
                    queue.get_nowait()
                await asyncio.sleep(0.3)  # many unchanged polls
                assert queue.empty(), "unchanged polls must not broadcast"
                with open_session(settings) as s:
                    gid = s.get(DownloadJob, job_id).aria2_gid
                server.downloads[gid]["script"].append(
                    _entry("active", completed=500, total=1000, speed=124)
                )
                ok = await _async_wait_for(lambda: not queue.empty(), timeout=3.0)
                assert ok, "changed bytes never broadcast"
                snap = queue.get_nowait()
                assert snap[0]["bytes_downloaded"] == 500
            finally:
                worker.unsubscribe(queue)
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


def test_slow_subscriber_dropped_at_bound_healthy_keeps_receiving(tmp_path):
    """Subscriber queues are bounded (64); a never-draining subscriber
    is dropped at the bound while a draining one keeps receiving."""
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, ep = _seed(settings)
        job_id = _seed_job(settings, ep, _t)
        worker = DownloadWorker(
            settings,
            poll_interval=0.01,
            limits_path=tmp_path / "download-limits.json",
        )
        slow = worker.subscribe()
        healthy = worker.subscribe()
        assert slow.maxsize == 64
        for i in range(1, 80):
            _set_job_fields(settings, job_id, bytes_downloaded=i)
            worker.broadcast()
            snap = healthy.get_nowait()  # healthy drains every broadcast
            assert snap[0]["bytes_downloaded"] == i
            if i == 65:
                # 64 queued for slow; the 65th changed broadcast drops it.
                assert slow not in worker._subscribers
        assert slow not in worker._subscribers
        assert healthy in worker._subscribers
        assert slow.qsize() <= 64
        worker.unsubscribe(healthy)
    finally:
        reset_engine()


def test_battery_park_stops_aria2_when_no_active_and_resumes_on_ac(tmp_path):
    """Jobs parked for battery with nothing active stop aria2 (idle
    True, jobs stay queued); AC + next job event restarts them."""
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t1, ep1 = _seed(settings, filename="one.mkv")
        _t2, ep2 = _seed(settings, filename="two.mkv")
        base = tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01"
        job1 = _seed_job(settings, ep1, _t1, dest_path=str(base / "one.mkv"))
        job2 = _seed_job(settings, ep2, _t2, dest_path=str(base / "two.mkv"))
        server = FakeAria2(default_script=COMPLETE_SCRIPT)
        server.next_script = ACTIVE_SCRIPT  # job1 stays active until cancelled
        worker, rpc, battery = _make_direct_worker(settings, tmp_path, server)

        async def run():
            try:
                await worker.start()
                await worker.enqueue([job1, job2])
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job1) == "active"
                )
                assert ok
                assert rpc.running
                battery["value"] = (20, True)  # now low + discharging
                await worker.cancel_job(job1)
                # job2 gets parked by the battery guard; with nothing
                # active aria2 must stop and the worker is idle.
                ok = await _async_wait_for(lambda: not rpc.running, timeout=3.0)
                assert ok, "aria2 kept running while jobs battery-parked"
                with open_session(settings) as s:
                    assert s.get(DownloadJob, job2).status == DownloadJobStatus.QUEUED
                assert worker.is_idle is True
                battery["value"] = (90, False)  # AC again
                await worker.enqueue([])  # next job event re-checks deferred
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job2) == "complete",
                    timeout=3.0,
                )
                assert ok, "parked job never started after AC resume"
            finally:
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


# ------------------------------------- downloads-v2: labels + clear-finished


def test_episode_code_from_variants():
    from app.schemas import episode_code_from

    assert episode_code_from(1, 2) == "S01E02"
    assert episode_code_from(1, None) == "S01"
    assert episode_code_from(None, 2) == "E02"
    assert episode_code_from(None, None) is None
    assert episode_code_from(12, 105) == "S12E105"


def test_download_job_labels_in_create_list_and_snapshot(tmp_path):
    with _harness(tmp_path) as h:
        _tv_title, tv_ep = _seed(
            h.settings,
            name="Mr. Robot",
            season=1,
            number=2,
            episode_name="m4ster-s1ave.aes",
        )
        _movie_title, movie_ep = _seed(
            h.settings,
            kind="movie",
            name="Some Movie",
            season=None,
            number=None,
            episode_name=None,
            filename="movie.mkv",
        )
        r = h.client.post("/api/downloads", json={"episode_ids": [tv_ep, movie_ep]})
        assert r.status_code == 201, r.text
        created = {j["episode_id"]: j for j in r.json()["jobs"]}
        assert created[tv_ep]["title_name"] == "Mr. Robot"
        assert created[tv_ep]["episode_code"] == "S01E02"
        assert created[tv_ep]["episode_name"] == "m4ster-s1ave.aes"
        assert created[movie_ep]["title_name"] == "Some Movie"
        assert created[movie_ep]["episode_code"] is None
        assert created[movie_ep]["episode_name"] is None

        listed = {j["episode_id"]: j for j in h.client.get("/api/downloads").json()}
        assert listed[tv_ep]["title_name"] == "Mr. Robot"
        assert listed[tv_ep]["episode_code"] == "S01E02"
        assert listed[tv_ep]["episode_name"] == "m4ster-s1ave.aes"
        assert listed[movie_ep]["title_name"] == "Some Movie"
        assert listed[movie_ep]["episode_code"] is None
        assert listed[movie_ep]["episode_name"] is None

        snap = {j["episode_id"]: j for j in h.worker.snapshot()}
        assert snap[tv_ep]["title_name"] == "Mr. Robot"
        assert snap[tv_ep]["episode_code"] == "S01E02"
        assert snap[tv_ep]["episode_name"] == "m4ster-s1ave.aes"
        assert snap[movie_ep]["title_name"] == "Some Movie"
        assert snap[movie_ep]["episode_code"] is None
        assert snap[movie_ep]["episode_name"] is None


def test_download_job_labels_partial_codes_and_orphan_episode(tmp_path):
    with _harness(tmp_path) as h:
        t1, e1 = _seed(
            h.settings,
            filename="season-only.mkv",
            season=3,
            number=None,
            episode_name="Season Only",
        )
        t2, e2 = _seed(
            h.settings,
            filename="number-only.mkv",
            season=None,
            number=7,
            episode_name="Number Only",
        )
        job1 = _seed_job(
            h.settings,
            e1,
            t1,
            dest_path="/tmp/season-only.mkv",
            status=DownloadJobStatus.COMPLETE,
        )
        job2 = _seed_job(
            h.settings,
            e2,
            t2,
            dest_path="/tmp/number-only.mkv",
            status=DownloadJobStatus.COMPLETE,
        )
        # Orphan-ish job: episode_id NULL (model allows it; FK is SET NULL
        # when an episode is deleted) -> labels null, never a 500.
        orphan_title, _orphan_ep = _seed(h.settings, name="Orphan Show")
        orphan_id = _seed_job(
            h.settings,
            None,
            orphan_title,
            dest_path="/tmp/orphan.mkv",
            status=DownloadJobStatus.ERROR,
        )

        r = h.client.get("/api/downloads")
        assert r.status_code == 200, r.text
        by_id = {j["id"]: j for j in r.json()}
        assert by_id[job1]["episode_code"] == "S03"
        assert by_id[job1]["episode_name"] == "Season Only"
        assert by_id[job2]["episode_code"] == "E07"
        assert by_id[job2]["episode_name"] == "Number Only"
        orphan = by_id[orphan_id]
        assert orphan["episode_id"] is None
        assert orphan["title_name"] == "Orphan Show"
        assert orphan["episode_code"] is None
        assert orphan["episode_name"] is None

        snap = {j["id"]: j for j in h.worker.snapshot()}
        assert snap[job1]["episode_code"] == "S03"
        assert snap[job2]["episode_code"] == "E07"
        assert snap[orphan_id]["title_name"] == "Orphan Show"
        assert snap[orphan_id]["episode_code"] is None
        assert snap[orphan_id]["episode_name"] is None


def test_imported_movie_job_has_no_episode_code_but_keeps_stem_name(tmp_path):
    with _harness(tmp_path) as h:
        tv_title, tv_ep = _seed(
            h.settings,
            name="Some Show",
            season=1,
            number=1,
            episode_name="Pilot",
        )
        movie_title, movie_ep = _seed(
            h.settings,
            kind="movie",
            name="Minority Report",
            year=2002,
            season=1,
            number=1,
            episode_name="Minority.Report.2002",
            filename="Minority.Report.2002.mkv",
        )
        tv_job = _seed_job(
            h.settings,
            tv_ep,
            tv_title,
            dest_path="/tmp/pilot.mkv",
            status=DownloadJobStatus.COMPLETE,
        )
        movie_job = _seed_job(
            h.settings,
            movie_ep,
            movie_title,
            dest_path="/tmp/Minority.Report.2002.mkv",
            status=DownloadJobStatus.COMPLETE,
        )

        r = h.client.get("/api/downloads")
        assert r.status_code == 200, r.text
        by_id = {j["id"]: j for j in r.json()}
        # Imported movies are seeded season=1/number=1; that must never
        # render as a fabricated S01E01, while the filename-stem episode
        # name is preserved verbatim.
        assert by_id[movie_job]["episode_code"] is None
        assert by_id[movie_job]["episode_name"] == "Minority.Report.2002"
        assert by_id[movie_job]["title_name"] == "Minority Report"
        assert by_id[tv_job]["episode_code"] == "S01E01"
        assert by_id[tv_job]["episode_name"] == "Pilot"

        snap = {j["id"]: j for j in h.worker.snapshot()}
        assert snap[movie_job]["episode_code"] is None
        assert snap[movie_job]["episode_name"] == "Minority.Report.2002"
        assert snap[tv_job]["episode_code"] == "S01E01"


def test_download_job_thumb_relpath_resolution(tmp_path):
    with _harness(tmp_path) as h:
        t_thumb, e_thumb = _seed(
            h.settings,
            name="Thumb Show",
            thumb_relpath="data/posters/ep-501.jpg",
            poster_relpath="data/posters/tvmaze-501.jpg",
        )
        t_poster, e_poster = _seed(
            h.settings,
            name="Poster Show",
            poster_relpath="data/posters/tvmaze-502.jpg",
        )
        t_none, e_none = _seed(h.settings, name="Plain Show")
        job_thumb = _seed_job(
            h.settings,
            e_thumb,
            t_thumb,
            dest_path="/tmp/thumb.mkv",
            status=DownloadJobStatus.COMPLETE,
        )
        job_poster = _seed_job(
            h.settings,
            e_poster,
            t_poster,
            dest_path="/tmp/poster.mkv",
            status=DownloadJobStatus.COMPLETE,
        )
        job_none = _seed_job(
            h.settings,
            e_none,
            t_none,
            dest_path="/tmp/plain.mkv",
            status=DownloadJobStatus.COMPLETE,
        )

        r = h.client.get("/api/downloads")
        assert r.status_code == 200, r.text
        by_id = {j["id"]: j for j in r.json()}
        assert by_id[job_thumb]["thumb_relpath"] == "data/posters/ep-501.jpg"
        assert by_id[job_poster]["thumb_relpath"] == "data/posters/tvmaze-502.jpg"
        assert by_id[job_none]["thumb_relpath"] is None

        snap = {j["id"]: j for j in h.worker.snapshot()}
        assert snap[job_thumb]["thumb_relpath"] == "data/posters/ep-501.jpg"
        assert snap[job_poster]["thumb_relpath"] == "data/posters/tvmaze-502.jpg"
        assert snap[job_none]["thumb_relpath"] is None


def test_clear_finished_deletes_only_complete_and_error_rows_not_files(tmp_path):
    with _harness(tmp_path) as h:
        title_id, ep = _seed(h.settings)
        keep_file = (
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        keep_file.parent.mkdir(parents=True)
        keep_file.write_bytes(b"payload")
        ids = {}
        for status in ("complete", "error", "queued", "active", "paused"):
            ids[status] = _seed_job(
                h.settings,
                ep,
                title_id,
                dest_path=str(keep_file),
                status=DownloadJobStatus(status),
            )

        r = h.client.post(
            "/api/downloads/clear-finished",
            json={"statuses": ["complete", "error", "queued", "active", "paused"]},
        )
        assert r.status_code == 200, r.text
        assert r.json() == {"deleted": 2}

        remaining = {j["id"] for j in h.client.get("/api/downloads").json()}
        assert remaining == {ids["queued"], ids["active"], ids["paused"]}
        assert {j["id"] for j in h.worker.snapshot()} == remaining
        # Files on disk are never touched by clear-finished.
        assert keep_file.exists()
        assert keep_file.read_bytes() == b"payload"


def test_clear_finished_defaults_subset_and_invalid_status(tmp_path):
    with _harness(tmp_path) as h:
        title_id, ep = _seed(h.settings)
        ids = {}
        for status in ("complete", "error", "queued", "paused"):
            ids[status] = _seed_job(
                h.settings,
                ep,
                title_id,
                dest_path=f"/tmp/clear-{status}.mkv",
                status=DownloadJobStatus(status),
            )

        # Unknown status strings fail schema validation with 422.
        for payload in (
            {"statuses": ["bogus"]},
            {"statuses": ["complete", "nope"]},
        ):
            r = h.client.post("/api/downloads/clear-finished", json=payload)
            assert r.status_code == 422, (payload, r.text)

        # An explicit empty list deletes nothing.
        r = h.client.post("/api/downloads/clear-finished", json={"statuses": []})
        assert r.status_code == 200, r.text
        assert r.json() == {"deleted": 0}
        assert len(h.client.get("/api/downloads").json()) == 4

        # Subset: only error goes.
        r = h.client.post("/api/downloads/clear-finished", json={"statuses": ["error"]})
        assert r.status_code == 200, r.text
        assert r.json() == {"deleted": 1}
        remaining = {j["id"] for j in h.client.get("/api/downloads").json()}
        assert remaining == {ids["complete"], ids["queued"], ids["paused"]}

        # Default (empty object): complete+error both go; queued/paused stay.
        r = h.client.post("/api/downloads/clear-finished", json={})
        assert r.status_code == 200, r.text
        assert r.json() == {"deleted": 1}
        remaining = {j["id"] for j in h.client.get("/api/downloads").json()}
        assert remaining == {ids["queued"], ids["paused"]}

        # No body at all also defaults (nothing left to delete -> 0).
        r = h.client.post("/api/downloads/clear-finished")
        assert r.status_code == 200, r.text
        assert r.json() == {"deleted": 0}


# ------------------------------------------------------- queue control plane


def _positions_by_id(client):
    return {j["id"]: j["queue_position"] for j in client.get("/api/downloads").json()}


def test_pause_all_blocks_starts_then_resume_all_starts_moved_job_first(tmp_path):
    """Pause-all pauses the active job and blocks queued starts
    even with a free slot; priority moves rewrite scheduler order;
    resume-all makes paused jobs eligible and the moved-up job (not the
    originally-first) is the next addUri."""
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        eps = []
        for n in (1, 2, 3):
            _t, ep = _seed(
                h.settings,
                filename=f"ep{n}.mkv",
                number=n,
                episode_name=f"Episode {n}",
            )
            eps.append(ep)
        created = h.client.post("/api/downloads", json={"episode_ids": eps})
        assert created.status_code == 201, created.text
        job_ids = [j["id"] for j in created.json()["jobs"]]
        _wait_job_status(h.client, job_ids[0], "active")
        _wait_for(lambda: len(server.added) == 1)  # concurrency 1

        r = h.client.post("/api/downloads/pause-all")
        assert r.status_code == 200, r.text
        assert r.json() == {"queue_paused": True, "paused": 1}
        assert server.pause_all_calls >= 1  # aria2.pauseAll passthrough used
        limits = h.client.get("/api/downloads/limits").json()
        assert limits["queue_paused"] is True
        persisted = json.loads((tmp_path / "download-limits.json").read_text())
        assert persisted["queue_paused"] is True

        jobs = {j["id"]: j for j in h.client.get("/api/downloads").json()}
        assert jobs[job_ids[0]]["status"] == "paused"
        assert jobs[job_ids[1]]["status"] == "queued"
        assert jobs[job_ids[2]]["status"] == "queued"
        time.sleep(0.3)
        assert len(server.added) == 1  # nothing new started while paused

        # Idempotent: second pause-all pauses nothing new.
        r2 = h.client.post("/api/downloads/pause-all")
        assert r2.json() == {"queue_paused": True, "paused": 0}

        # Move job 3 to the front of the queue (two "up" swaps).
        r = h.client.post(
            f"/api/downloads/{job_ids[2]}/priority", json={"direction": "up"}
        )
        assert r.status_code == 200, r.text
        assert r.json()["queue_position"] == 2
        r = h.client.post(
            f"/api/downloads/{job_ids[2]}/priority", json={"direction": "up"}
        )
        assert r.status_code == 200, r.text
        assert r.json()["queue_position"] == 1
        positions = _positions_by_id(h.client)
        assert positions == {job_ids[2]: 1, job_ids[0]: 2, job_ids[1]: 3}

        # Moving the front job up again is a no-op (still front).
        r = h.client.post(
            f"/api/downloads/{job_ids[2]}/priority", json={"direction": "up"}
        )
        assert r.status_code == 200 and r.json()["queue_position"] == 1

        r = h.client.post("/api/downloads/resume-all")
        assert r.status_code == 200, r.text
        assert r.json() == {"queue_paused": False, "resumed": 1}
        assert h.client.get("/api/downloads/limits").json()["queue_paused"] is False

        started = _wait_job_status(h.client, job_ids[2], "active")
        assert started["queue_position"] is None  # active jobs have no position
        time.sleep(0.2)
        assert len(server.added) == 2  # concurrency 1: only the moved job started
        jobs = {j["id"]: j for j in h.client.get("/api/downloads").json()}
        assert jobs[job_ids[0]]["status"] == "queued"
        assert jobs[job_ids[1]]["status"] == "queued"
        # The second addUri is for job 3's file (ep3.mkv).
        second_gid = list(server.added)[1]
        assert server.added[second_gid]["options"]["out"] == "ep3.mkv"
        positions = _positions_by_id(h.client)
        assert positions[job_ids[2]] is None
        assert positions[job_ids[0]] == 1 and positions[job_ids[1]] == 2


def test_priority_move_rejects_active_and_complete_jobs(tmp_path):
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        _t, ep = _seed(h.settings)
        created = h.client.post("/api/downloads", json={"episode_ids": [ep]})
        job_id = created.json()["jobs"][0]["id"]
        _wait_job_status(h.client, job_id, "active")
        r = h.client.post(f"/api/downloads/{job_id}/priority", json={"direction": "up"})
        assert r.status_code == 409, r.text
        r = h.client.post(f"/api/downloads/{job_id}/cancel")
        assert r.status_code == 200, r.text
        _wait_job_status(h.client, job_id, "error")
        r = h.client.post(
            f"/api/downloads/{job_id}/priority", json={"direction": "down"}
        )
        assert r.status_code == 409, r.text
        r = h.client.post("/api/downloads/99999/priority", json={"direction": "up"})
        assert r.status_code == 404, r.text
        r = h.client.post(
            f"/api/downloads/{job_id}/priority", json={"direction": "sideways"}
        )
        assert r.status_code == 422, r.text


def test_priority_move_down_changes_queue_positions(tmp_path):
    server = FakeAria2(default_script=ACTIVE_SCRIPT)
    with _harness(tmp_path, server=server) as h:
        eps = []
        for n in (1, 2):
            _t, ep = _seed(h.settings, filename=f"ep{n}.mkv", number=n)
            eps.append(ep)
        created = h.client.post("/api/downloads", json={"episode_ids": eps})
        job1, job2 = [j["id"] for j in created.json()["jobs"]]
        _wait_job_status(h.client, job1, "active")  # concurrency 1: job2 queued
        r = h.client.post(f"/api/downloads/{job2}/priority", json={"direction": "down"})
        assert r.status_code == 200, r.text  # already last: no-op
        assert r.json()["queue_position"] == 1  # only queued/paused ranked set
        assert r.json()["priority"] == 0  # untouched at the boundary


def test_queue_paused_persists_in_limits_file_across_worker_restart(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        w1 = DownloadWorker(settings, limits_path=tmp_path / "download-limits.json")

        async def pause(w):
            return await w.pause_all()

        assert asyncio.run(pause(w1)) == {"queue_paused": True, "paused": 0}
        w2 = DownloadWorker(settings, limits_path=tmp_path / "download-limits.json")
        assert w2.get_limits().queue_paused is True
        assert w2.get_limits().to_dict()["queue_paused"] is True

        async def resume(w):
            return await w.resume_all()

        asyncio.run(resume(w2))
        w3 = DownloadWorker(settings, limits_path=tmp_path / "download-limits.json")
        assert w3.get_limits().queue_paused is False
    finally:
        reset_engine()


# ------------------------------------------------------------- auto-retry


def test_retryable_error_classification_table():
    from types import SimpleNamespace

    from app.downloads.worker import is_retryable_error

    retryable = [
        "connection reset by peer",
        "Connection timed out",
        "network unreachable",
        "HTTP 503 Service Unavailable",
        "502 Bad Gateway",
        "server error: HTTP 500",
        "HTTP 429 Too Many Requests",
        "temporary failure in name resolution",
        "download polling failed: connection refused",
    ]
    non_retryable = [
        "HTTP 404 Not Found",
        "403 Forbidden",
        "file not found on server",
        "no space left on device",
        "insufficient space: needs 5 bytes, free 1 bytes",
        "permission denied",
        "cancelled by user",
        "download removed",
        "boom",
        "",
        None,
    ]
    for text in retryable:
        assert is_retryable_error(SimpleNamespace(error=text)) is True, text
        assert is_retryable_error(text) is True, text
        assert is_retryable_error({"error": text}) is True, text
    for text in non_retryable:
        assert is_retryable_error(SimpleNamespace(error=text)) is False, text
    # Explicit non-retryable signals win over retryable words.
    assert (
        is_retryable_error(SimpleNamespace(error="HTTP 404 after connection reset"))
        is False
    )
    # aria2 timeout errorCode consults when attached.
    assert is_retryable_error(SimpleNamespace(error="mystery", error_code=2)) is True
    assert is_retryable_error(SimpleNamespace(error="mystery", error_code=9)) is False


def test_retryable_failure_reschedules_with_backoff_and_starts_after_due(tmp_path):
    """A transient error parks the job queued with attempts=1
    and retry_at=now+30s (fake clock); the scheduler does not start it
    early, and starts it once the clock passes retry_at."""
    from datetime import datetime, timedelta, timezone

    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, episode_id, title_id, dest_path=dest)
        server = FakeAria2(
            default_script=[
                _entry(
                    "error",
                    completed=10,
                    total=1000,
                    error="HTTP 503 Service Unavailable",
                )
            ]
        )
        clock = {"now": datetime(2026, 12, 12, 12, 0, 0, tzinfo=timezone.utc)}
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)
        worker._now_fn = lambda: clock["now"]

        async def run():
            try:
                await worker.start()
                await worker.enqueue([job_id])

                def _scheduled():
                    with open_session(settings) as s:
                        job = s.get(DownloadJob, job_id)
                        if job.status == DownloadJobStatus.QUEUED and job.attempts == 1:
                            return job.retry_at
                        return None

                ok = await _async_wait_for(lambda: _scheduled() is not None)
                assert ok, "job never rescheduled with attempts=1"
                retry_at = _scheduled()
                assert retry_at is not None
                naive_retry = (
                    retry_at.replace(tzinfo=None) if retry_at.tzinfo else retry_at
                )
                expected = (clock["now"] + timedelta(seconds=30)).replace(tzinfo=None)
                assert naive_retry == expected
                with open_session(settings) as s:
                    job = s.get(DownloadJob, job_id)
                    assert job.aria2_gid is None
                    assert "503" in job.error
                    assert s.get(Episode, episode_id).status == EpisodeStatus.AVAILABLE
                assert len(server.added) == 1
                # The failure path itself parked the job (no
                # enqueue() rescue involved at any point below).
                assert job_id in worker._retry_waiting

                # Not started before due even after a scheduler wake.
                await asyncio.sleep(0.2)
                worker._wake_up()
                await asyncio.sleep(0.2)
                assert len(server.added) == 1

                # Advance the fake clock past retry_at. With a real clock
                # the scheduler's wait_for(retry timeout) would fire by
                # itself here; _wake_up() simulates exactly that expiry
                # (this is the test's only scheduler nudge — crucially
                # NO enqueue() call, which previously rescued promotion
                # via _promote_due_retries on the enqueue path). The
                # loop top must restart the job DB-driven on its own.
                clock["now"] = clock["now"] + timedelta(seconds=31)
                server.next_script = COMPLETE_SCRIPT
                worker._wake_up()
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete",
                    timeout=5.0,
                )
                assert ok, "job never started/completed after retry_at"
                assert len(server.added) == 2
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert job.status == DownloadJobStatus.COMPLETE
            assert job.retry_at is None
            assert job.attempts == 0  # MINOR: no stale Retry n/3 on complete
    finally:
        reset_engine()


def test_retry_attempts_exhausted_goes_terminal(tmp_path):
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, episode_id, title_id, dest_path=dest)
        _set_job_fields(settings, job_id, attempts=3)
        server = FakeAria2(
            default_script=[
                _entry("error", completed=10, total=1000, error="connection reset")
            ]
        )
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)

        async def run():
            try:
                await worker.start()
                await worker.enqueue([job_id])
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "error",
                    timeout=5.0,
                )
                assert ok
                with open_session(settings) as s:
                    job = s.get(DownloadJob, job_id)
                    assert job.attempts == 3 and job.retry_at is None
            finally:
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


def test_manual_retry_resets_attempts_and_clears_retry_at(tmp_path):
    """Manual retry (existing error/paused-only behavior) also
    resets the auto-retry budget."""
    server = FakeAria2(
        default_script=[_entry("error", completed=10, total=1000, error="boom")]
    )
    with _harness(tmp_path, server=server) as h:
        _t, episode_id = _seed(h.settings)
        created = h.client.post("/api/downloads", json={"episode_ids": [episode_id]})
        job_id = created.json()["jobs"][0]["id"]
        _wait_job_status(h.client, job_id, "error")
        _set_job_fields(h.settings, job_id, attempts=3)

        server.next_script = COMPLETE_SCRIPT
        r = h.client.post(f"/api/downloads/{job_id}/retry")
        assert r.status_code == 200, r.text
        assert r.json()["attempts"] == 0
        assert r.json()["retry_at"] is None
        done = _wait_job_status(h.client, job_id, "complete")
        assert done["attempts"] == 0


# --------------------------------------- retry promotion


def test_retry_promotes_without_enqueue_and_scheduler_does_not_spin(
    tmp_path, monkeypatch
):
    """Regression (real clock, short backoff): a transient failure
    must restart on its own when retry_at comes due — NO enqueue()
    call and NO manual wake after the initial enqueue. The scheduler
    timeout fires by itself, loop-top DB promotion requeues the job.
    Spin bound: worker._scheduler_iterations (documented test seam,
    incremented once per scheduler loop pass) stays bounded both
    while the retry is future-dated and across the whole run; the
    old max(0.0, ...) timeout busy-spun thousands of passes here."""
    import app.downloads.worker as worker_module

    monkeypatch.setattr(worker_module, "RETRY_BACKOFF_SECONDS", (0.5, 120, 600))
    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        title_id, episode_id = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, episode_id, title_id, dest_path=dest)
        server = FakeAria2(
            default_script=[
                _entry(
                    "error",
                    completed=10,
                    total=1000,
                    error="HTTP 503 Service Unavailable",
                )
            ]
        )
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)

        async def run():
            try:
                await worker.start()
                await worker.enqueue([job_id])

                def _scheduled():
                    with open_session(settings) as s:
                        job = s.get(DownloadJob, job_id)
                        return (
                            job.status == DownloadJobStatus.QUEUED and job.attempts == 1
                        )

                ok = await _async_wait_for(_scheduled, timeout=30.0)
                assert ok, "job never rescheduled with attempts=1"
                assert job_id in worker._retry_waiting
                server.next_script = COMPLETE_SCRIPT  # retry attempt completes

                # Future-retry window: scheduler must be blocked in its
                # timed wait, not spinning (due is ~0.5s out).
                before = worker._scheduler_iterations
                await asyncio.sleep(0.15)
                assert worker._scheduler_iterations - before <= 2, (
                    "scheduler busy-spun while retry was future-dated"
                )

                # No enqueue(), no _wake_up(): the wait timeout fires,
                # DB-driven promotion restarts the job by itself.
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete",
                    timeout=30.0,
                )
                assert ok, "retry never restarted without an enqueue() rescue"
                assert len(server.added) == 2
                assert worker._scheduler_iterations - before <= 20, (
                    "scheduler loop iterations unbounded across retry promotion"
                )
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert job.status == DownloadJobStatus.COMPLETE
            assert job.attempts == 0
            assert job.retry_at is None
    finally:
        reset_engine()


def test_next_retry_timeout_never_zero_and_due_is_none(tmp_path):
    """_next_retry_timeout returns None (never 0.0)
    when nothing is pending AND when the earliest retry is already
    due; a future retry yields its positive remaining seconds."""
    from datetime import datetime, timedelta, timezone

    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, episode_id = _seed(settings)
        job_id = _seed_job(settings, episode_id, _t)
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, FakeAria2())
        clock = {"now": datetime(2026, 12, 12, 12, 0, 0, tzinfo=timezone.utc)}
        worker._now_fn = lambda: clock["now"]

        assert worker._next_retry_timeout() is None  # no retry pending

        _set_job_fields(settings, job_id, retry_at=clock["now"] + timedelta(seconds=30))
        timeout = worker._next_retry_timeout()
        assert timeout is not None and timeout > 0
        assert timeout == pytest.approx(30.0)

        _set_job_fields(settings, job_id, retry_at=clock["now"] - timedelta(seconds=5))
        assert worker._next_retry_timeout() is None  # due -> None, not 0.0

        _set_job_fields(settings, job_id, retry_at=clock["now"])
        assert worker._next_retry_timeout() is None  # exactly due -> None
    finally:
        reset_engine()


def test_due_retry_with_full_concurrency_does_not_spin(tmp_path):
    """A due retry waiting behind a full concurrency
    slot must block on the wake event (timeout None), not loop. It is
    promoted onto the internal queue exactly once."""
    from datetime import datetime, timedelta, timezone

    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t1, ep1 = _seed(settings, filename="busy.mkv")
        _t2, ep2 = _seed(settings, filename="retry.mkv")
        base = tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01"
        busy_id = _seed_job(settings, ep1, _t1, dest_path=str(base / "busy.mkv"))
        retry_id = _seed_job(settings, ep2, _t2, dest_path=str(base / "retry.mkv"))
        _set_job_fields(
            settings,
            retry_id,
            attempts=1,
            retry_at=datetime.now(timezone.utc) - timedelta(seconds=5),
        )
        server = FakeAria2(default_script=ACTIVE_SCRIPT)  # busy job never finishes
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)

        async def run():
            try:
                await worker.start()  # reconcile enqueues both; no enqueue() here
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, busy_id) == "active"
                )
                assert ok
                before = worker._scheduler_iterations
                await asyncio.sleep(0.3)
                assert worker._scheduler_iterations - before <= 3, (
                    "scheduler busy-spun on a due retry behind full concurrency"
                )
                assert len(server.added) == 1  # retry not started (slot full)
                assert worker._next_retry_timeout() is None
                assert list(worker._queue._queue).count(retry_id) == 1
            finally:
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


def test_queue_paused_due_retry_does_not_spin_then_starts_on_resume_all(tmp_path):
    """While queue_paused is set, a due retry blocks indefinitely (bounded loop
    iterations, retry queued exactly once, nothing started); resume-all
    then starts the due retry through the normal gates."""
    from datetime import datetime, timedelta, timezone

    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, episode_id = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, episode_id, _t, dest_path=dest)
        _set_job_fields(
            settings,
            job_id,
            attempts=1,
            retry_at=datetime.now(timezone.utc) - timedelta(seconds=5),
        )
        server = FakeAria2(default_script=COMPLETE_SCRIPT)
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)
        worker._set_queue_paused(True)

        async def run():
            try:
                await worker.start()
                before = worker._scheduler_iterations
                await asyncio.sleep(0.3)
                assert worker._scheduler_iterations - before <= 2, (
                    "scheduler busy-spun while queue_paused"
                )
                assert len(server.added) == 0
                assert list(worker._queue._queue).count(job_id) == 1
                await worker.resume_all()
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete",
                    timeout=5.0,
                )
                assert ok, "due retry never started after resume-all"
                assert len(server.added) == 1
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert job.attempts == 0 and job.retry_at is None
    finally:
        reset_engine()


def test_battery_deferred_due_retry_does_not_spin(tmp_path):
    """A due retry parked by the battery guard stays
    deferred (DB-driven promotion must skip deferred jobs, not
    re-enqueue them every loop pass) and the scheduler blocks; the
    next job event after AC restarts it."""
    from datetime import datetime, timedelta, timezone

    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, episode_id = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, episode_id, _t, dest_path=dest)
        _set_job_fields(
            settings,
            job_id,
            attempts=1,
            retry_at=datetime.now(timezone.utc) - timedelta(seconds=5),
        )
        server = FakeAria2(default_script=COMPLETE_SCRIPT)
        worker, _rpc, battery = _make_direct_worker(
            settings, tmp_path, server, battery=(10, True)
        )

        async def run():
            try:
                await worker.start()
                ok = await _async_wait_for(lambda: job_id in worker._deferred)
                assert ok, "due retry never battery-parked"
                before = worker._scheduler_iterations
                await asyncio.sleep(0.3)
                assert worker._scheduler_iterations - before <= 2, (
                    "scheduler busy-spun on a battery-deferred due retry"
                )
                assert len(server.added) == 0
                assert worker._next_retry_timeout() is None
                battery["value"] = (90, False)  # AC again
                await worker.enqueue([])  # next job event re-checks deferred
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete",
                    timeout=5.0,
                )
                assert ok, "deferred retry never started after AC"
                assert len(server.added) == 1
            finally:
                await worker.stop()

        asyncio.run(run())
    finally:
        reset_engine()


def test_reconcile_after_restart_starts_due_retry_without_enqueue(tmp_path):
    """Explicit reconcile-path test (kept): a queued job left in the DB
    with a past retry_at (server died after the failure was persisted)
    is started by start()'s reconcile + scheduler alone — no
    enqueue() call. Fresh worker: _retry_waiting starts empty, so
    this exercises the DB/recconcile path, not the in-memory set."""
    from datetime import datetime, timedelta, timezone

    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, episode_id = _seed(settings)
        dest = str(
            tmp_path / "library" / "TV" / "Mr. Robot (2015)" / "Season 01" / "ep.mkv"
        )
        job_id = _seed_job(settings, episode_id, _t, dest_path=dest)
        _set_job_fields(
            settings,
            job_id,
            attempts=2,
            retry_at=datetime.now(timezone.utc) - timedelta(seconds=10),
        )
        server = FakeAria2(default_script=COMPLETE_SCRIPT)
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, server)

        async def run():
            try:
                await worker.start()  # reconcile only; deliberately no enqueue()
                ok = await _async_wait_for(
                    lambda: _job_status_value(settings, job_id) == "complete",
                    timeout=5.0,
                )
                assert ok, "reconciled due retry never started"
                assert len(server.added) == 1
            finally:
                await worker.stop()

        asyncio.run(run())
        with open_session(settings) as s:
            job = s.get(DownloadJob, job_id)
            assert job.attempts == 0 and job.retry_at is None
    finally:
        reset_engine()


def test_reconcile_skips_retry_waiting_ids(tmp_path):
    """Restart sweep on a running worker must not double-enqueue jobs
    the scheduler is already parking in _retry_waiting."""
    from datetime import datetime, timedelta, timezone

    settings = Settings(db_path=tmp_path / "t.db", library_path=tmp_path / "library")
    init_db(settings)
    try:
        _t, episode_id = _seed(settings)
        job_id = _seed_job(settings, episode_id, _t)
        _set_job_fields(
            settings,
            job_id,
            attempts=1,
            retry_at=datetime.now(timezone.utc) + timedelta(seconds=600),
        )
        worker, _rpc, _batt = _make_direct_worker(settings, tmp_path, FakeAria2())
        worker._retry_waiting.add(job_id)
        assert worker._reconcile_on_start() == []
    finally:
        reset_engine()
