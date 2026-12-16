"""Phase-6 live audit harness: both-servers diff, migration dry-runs, idle.

Run stages separately:

    PYTHONPATH=<worktree>/backend <venv python> \
        testdata/parity/audit_phase6.py live|migration|idle|all

Ports: Python 18793, Go 18794 (only these; stopped at stage end, own
PIDs only). State under ~/.cache/agent-tmp/opencode/go-phase6-qa/audit/.
Writes phase6-diff-report.json next to this script (live stage).
"""

import hashlib
import json
import os
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from capture_phase6 import FAKE_TMDB_KEY, build_seed  # noqa: E402

QA = Path.home() / ".cache/agent-tmp/opencode/go-phase6-qa"
AUDIT_ROOT = QA / "audit"
PY_PORT = 18793
GO_PORT = 18794
GO_BIN = QA / "bin" / "circleflix"
BACKEND = HERE.parents[1] / "backend"
PYBIN = str(HERE.parents[3] / ".venv" / "bin" / "python")

DENYLIST_GLOBAL = [
    # (path suffix, justification)
    ("free_bytes", "host disk free bytes at request time (Phase-0 volatile)"),
    ("total_bytes_disk", "n/a placeholder"),
]
# total_bytes in stats is disk total; in jobs/episodes it is a size.
# Handled contextually in normalize(): only stats.total_bytes and
# settings library_info.free_bytes are disk figures.


def scrub(value, root: Path):
    if isinstance(value, str):
        return value.replace(str(root), "<ROOT>")
    if isinstance(value, list):
        return [scrub(v, root) for v in value]
    if isinstance(value, dict):
        return {k: scrub(v, root) for k, v in value.items()}
    return value


def normalize(body, root: Path, case):
    """Replace the server root with <ROOT>, apply per-case denylist."""
    body = scrub(body, root)
    deny = set(case.get("deny", []))

    def walk(v, path=""):
        if isinstance(v, dict):
            out = {}
            for k, val in v.items():
                p = f"{path}.{k}" if path else k
                if p in deny or k in deny:
                    out[k] = "<DENYLISTED>"
                elif k in ("created_at", "updated_at") and case.get("ts"):
                    out[k] = "<TS>"
                elif (
                    path == "" and k == "total_bytes" and case["id"] == "library_stats"
                ):
                    out[k] = "<VOLATILE>"
                else:
                    out[k] = walk(val, p)
            return out
        if isinstance(v, list):
            return [walk(x, path) for x in v]
        return v

    return walk(body)


def compare(a, b, path=""):
    diffs = []
    if type(a) is bool or type(b) is bool:
        if a is not b:
            diffs.append(path or "<root>")
        return diffs
    if isinstance(a, (int, float)) and isinstance(b, (int, float)):
        if a != b:
            diffs.append(path or "<root>")
        return diffs
    if type(a) is not type(b):
        # int/float already handled; None vs value, str vs num, list vs dict
        diffs.append(path or "<root>")
        return diffs
    if isinstance(a, dict):
        for k in sorted(set(a) | set(b)):
            p = f"{path}.{k}" if path else k
            if k not in a or k not in b:
                diffs.append(p)
            else:
                diffs.extend(compare(a[k], b[k], p))
    elif isinstance(a, list):
        if len(a) != len(b):
            diffs.append(f"{path}.length")
        for i, (x, y) in enumerate(zip(a, b)):
            diffs.extend(compare(x, y, f"{path}[{i}]"))
    else:
        if a != b:
            diffs.append(path or "<root>")
    return diffs


def serve_env(root: Path, port: int) -> dict:
    return {
        "PATH": os.environ.get("PATH", ""),
        "HOME": str(root / "home"),
        "PYTHONPATH": str(BACKEND),
        "PYTHONDONTWRITEBYTECODE": "1",
        "CIRCLEFLIX_CONFIG_DIR": str(root / "config"),
        "CIRCLEFLIX_STATE_DIR": str(root / "state"),
        "CIRCLEFLIX_DB_PATH": str(root / "db.sqlite"),
        "CIRCLEFLIX_LIBRARY": str(root / "library"),
        "CIRCLEFLIX_PORT": str(port),
        "CIRCLEFLIX_PLAYER": "none",
        "CIRCLEFLIX_TMDB_API_KEY": FAKE_TMDB_KEY,
        "CIRCLEFLIX_UPDATE_CHECK_ENABLED": "0",
        "CIRCLEFLIX_STREAM_CACHE_MAX_BYTES": "3221225472",
        "PYTHONHASHSEED": "0",
    }


def start_py(root: Path, port=PY_PORT):
    log = open(root / "py-server.log", "ab")
    proc = subprocess.Popen(
        [
            PYBIN,
            "-m",
            "uvicorn",
            "app.main:app",
            "--host",
            "127.0.0.1",
            "--port",
            str(port),
        ],
        env=serve_env(root, port),
        cwd=str(root),
        stdout=log,
        stderr=log,
        start_new_session=True,
    )
    return proc


def start_go(root: Path, port=GO_PORT, bin_path=None):
    log = open(root / "go-server.log", "ab")
    proc = subprocess.Popen(
        [str(bin_path or GO_BIN), "--console", "-port", str(port)],
        env=serve_env(root, port),
        cwd=str(root),
        stdout=log,
        stderr=log,
        start_new_session=True,
    )
    return proc


def stop(proc):
    if proc is None or proc.poll() is not None:
        return
    try:
        os.killpg(proc.pid, signal.SIGTERM)
    except (ProcessLookupError, PermissionError):
        proc.terminate()
    try:
        proc.wait(timeout=6)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            proc.kill()
        proc.wait(timeout=6)


def request(port, method, path, body=None, timeout=20):
    url = f"http://127.0.0.1:{port}{path}"
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if data else {}
    if method in ("POST", "PUT", "PATCH", "DELETE") and body is None:
        data = b"{}"
        headers = {"Content-Type": "application/json"}
    req = urllib.request.Request(url, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode()
            try:
                return resp.status, json.loads(raw)
            except ValueError:
                return resp.status, {"_text": raw[:200]}
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return e.code, json.loads(raw)
        except ValueError:
            return e.code, {"_text": raw[:200]}
    except Exception as e:  # connection reset / server panic drops the conn
        return 0, {"_transport_error": f"{type(e).__name__}: {e}"[:200]}


def wait_health(port, proc, label, timeout=30):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise RuntimeError(f"{label} exited early rc={proc.returncode}")
        try:
            status, _ = request(port, "GET", "/api/health", timeout=3)
            if status == 200:
                return
        except Exception:
            pass
        time.sleep(0.2)
    raise RuntimeError(f"{label} never healthy on {port}")


class BothServers:
    def __init__(self):
        self.py_root = AUDIT_ROOT / "py"
        self.go_root = AUDIT_ROOT / "go"
        self.py_proc = None
        self.go_proc = None
        self.ids = None

    def reset(self):
        self.stop_all()
        self.py_ids = build_seed(self.py_root)
        self.go_ids = build_seed(self.go_root)
        assert self.py_ids == self.go_ids, (self.py_ids, self.go_ids)
        self.ids = self.py_ids

    def start(self):
        self.py_proc = start_py(self.py_root)
        wait_health(PY_PORT, self.py_proc, "python")
        self.go_proc = start_go(self.go_root)
        wait_health(GO_PORT, self.go_proc, "go")

    def stop_all(self):
        stop(self.py_proc)
        stop(self.go_proc)
        self.py_proc = self.go_proc = None

    def call(self, side, method, path, body=None):
        root = self.py_root if side == "py" else self.go_root
        port = PY_PORT if side == "py" else GO_PORT
        path = path.replace("<ROOT>", str(root))
        if body is not None:
            body = json.loads(json.dumps(body).replace("<ROOT>", str(root)))
        return request(port, method, path, body)


def run_case(servers: BothServers, case: dict, results: list):
    entry = {"id": case["id"]}
    if case.get("skip"):
        entry.update(verdict="skipped", reason=case["skip"])
        results.append(entry)
        return entry
    raw = {}
    statuses = {}
    normalized = {}
    for side in ("py", "go"):
        status, body = servers.call(
            side, case["method"], case["path"], case.get("body")
        )
        statuses[side] = status
        root = servers.py_root if side == "py" else servers.go_root
        normalized[side] = normalize(body, root, case)
        raw[side] = scrub(body, root)
    diffs = []
    if statuses["py"] != statuses["go"]:
        diffs.append("<status>")
    diffs.extend(compare(normalized["py"], normalized["go"]))
    entry["status_py"] = statuses["py"]
    entry["status_go"] = statuses["go"]
    entry["diff_paths"] = diffs
    if not diffs:
        entry["verdict"] = "match"
    elif (statuses["py"] == 404) != (statuses["go"] == 404):
        entry["verdict"] = "missing"
    else:
        entry["verdict"] = "diff"
    if case.get("classify"):
        entry["classification"] = case["classify"]
    if entry["verdict"] in ("diff", "missing"):
        entry["body_py"] = raw["py"]
        entry["body_go"] = raw["go"]
    results.append(entry)
    print(
        f"{case['id']}: {entry['verdict']} py={statuses['py']} go={statuses['go']} diffs={diffs[:8]}"
    )
    return entry


READ_CASES = [
    {"id": "health", "method": "GET", "path": "/api/health", "deny": ["port"]},
    {"id": "home", "method": "GET", "path": "/api/home"},
    {"id": "titles_list", "method": "GET", "path": "/api/titles"},
    {"id": "titles_kind_tv", "method": "GET", "path": "/api/titles?kind=tv"},
    {"id": "titles_q", "method": "GET", "path": "/api/titles?q=Audit"},
    {"id": "titles_sort_az", "method": "GET", "path": "/api/titles?sort=az"},
    {
        "id": "titles_filter_empty",
        "method": "GET",
        "path": "/api/titles?filter=",
        "classify": "known intentional deviation (?filter= empty: Python 400, Go treats absent)",
    },
    {"id": "titles_sort_bogus", "method": "GET", "path": "/api/titles?sort=bogus"},
    {"id": "title1_detail", "method": "GET", "path": "/api/titles/1"},
    {"id": "movie_detail", "method": "GET", "path": "/api/titles/2"},
    {"id": "episode1", "method": "GET", "path": "/api/episodes/1"},
    {"id": "episode2", "method": "GET", "path": "/api/episodes/2"},
    {"id": "episode_unknown", "method": "GET", "path": "/api/episodes/9999"},
    {"id": "title_unknown", "method": "GET", "path": "/api/titles/9999"},
    {
        "id": "library_stats",
        "method": "GET",
        "path": "/api/library/stats",
        "deny": ["free_bytes"],
        "classify": "known intentional deviation (stats derived-dest fallback missing in Go) if ep3 differs",
    },
    {
        "id": "settings_get",
        "method": "GET",
        "path": "/api/settings",
        "deny": ["library_info.free_bytes"],
    },
    {"id": "update_check_get", "method": "GET", "path": "/api/settings/update-check"},
    {"id": "limits_get", "method": "GET", "path": "/api/downloads/limits"},
    {"id": "downloads_list", "method": "GET", "path": "/api/downloads"},
    {
        "id": "downloads_active_only",
        "method": "GET",
        "path": "/api/downloads?active_only=true",
    },
    {"id": "playback_active", "method": "GET", "path": "/api/playback/active"},
    {"id": "tracks_ep1", "method": "GET", "path": "/api/playback/1/tracks"},
    {
        "id": "settings_pick_headless",
        "method": "POST",
        "path": "/api/settings/library/pick",
        "body": {},
    },
    {
        "id": "player_test_none",
        "method": "POST",
        "path": "/api/settings/player/test",
        "body": {"mode": "none"},
    },
    {
        "id": "player_test_missing",
        "method": "POST",
        "path": "/api/settings/player/test",
        "body": {"player_path": "/nonexistent/audit-player-xyz"},
    },
    {
        "id": "limits_put_invalid_422",
        "method": "PUT",
        "path": "/api/downloads/limits",
        "body": {"max_concurrent_downloads": 9},
        "classify": "known intentional deviation (Huma string detail vs FastAPI detail list) if body shape differs",
    },
    {
        "id": "download_pause_complete_409",
        "method": "POST",
        "path": "/api/downloads/1/pause",
        "body": {},
    },
]

# Each mutation group: (group_name, [cases]) — servers reset+restarted per group.
MUTATION_GROUPS = [
    (
        "create_existing",
        [
            {
                "id": "title_create_existing_200",
                "method": "POST",
                "path": "/api/titles",
                "body": {"source_url": "https://example.invalid/audit-show"},
            },
        ],
    ),
    (
        "remap",
        [
            {
                "id": "episode_patch_remap",
                "method": "PATCH",
                "path": "/api/episodes/2",
                "body": {"season_number": 2, "number": 5},
            },
            {"id": "episode_patch_after", "method": "GET", "path": "/api/episodes/2"},
        ],
    ),
    (
        "delete_files_watched",
        [
            {
                "id": "delete_files_watched",
                "method": "POST",
                "path": "/api/library/delete-files",
                "body": {"scope": "watched"},
            },
            {
                "id": "delete_files_watched_ep_after",
                "method": "GET",
                "path": "/api/episodes/1",
            },
        ],
    ),
    (
        "delete_files_unwatched",
        [
            {
                "id": "delete_files_unwatched_movie",
                "method": "POST",
                "path": "/api/library/delete-files",
                "body": {"scope": "unwatched", "title_id": 2},
            },
        ],
    ),
    (
        "title_delete_false",
        [
            {
                "id": "title_delete_files_false",
                "method": "DELETE",
                "path": "/api/titles/3",
            },
            {"id": "title_delete_then_404", "method": "GET", "path": "/api/titles/3"},
        ],
    ),
    (
        "title_delete_true",
        [
            {
                "id": "title_delete_files_true",
                "method": "DELETE",
                "path": "/api/titles/2?delete_files=true",
            },
        ],
    ),
    (
        "import_scan",
        [
            {
                "id": "import_scan",
                "method": "POST",
                "path": "/api/import/scan",
                "body": {"path": "<ROOT>/home/scan-src"},
            },
        ],
    ),
    (
        "import_commit",
        [
            {
                "id": "import_commit_ep2",
                "method": "POST",
                "path": "/api/import/commit",
                "body": {
                    "items": [
                        {
                            "src_path": "<ROOT>/home/scan-src/Audit.Show.S01E02.1080p.mkv",
                            "episode_id": 2,
                        }
                    ]
                },
            },
            {
                "id": "import_commit_episode_after",
                "method": "GET",
                "path": "/api/episodes/2",
            },
        ],
    ),
    (
        "pause_resume_all",
        [
            {
                "id": "pause_all_seeded",
                "method": "POST",
                "path": "/api/downloads/pause-all",
                "body": {},
            },
            {
                "id": "limits_after_pause_all",
                "method": "GET",
                "path": "/api/downloads/limits",
            },
            {
                "id": "resume_all_seeded",
                "method": "POST",
                "path": "/api/downloads/resume-all",
                "body": {},
            },
        ],
    ),
    (
        "clear_finished",
        [
            {
                "id": "clear_finished_seeded",
                "method": "POST",
                "path": "/api/downloads/clear-finished",
                "body": {},
            },
            {"id": "downloads_after_clear", "method": "GET", "path": "/api/downloads"},
        ],
    ),
]

SKIPPED_LIVE = [
    {
        "id": "title_create_new_live",
        "skip": "needs live CircleFTP resolver network; Python golden captured with fake resolver (capture_phase6.py)",
    },
    {
        "id": "title_match_live",
        "skip": "needs fake TVmaze/posts transports; no injection point in released binaries (Python golden captured)",
    },
    {
        "id": "title_enrich_live",
        "skip": "background upstream TVmaze enrichment; fake transports only in-process (Python golden captured). Go enrich is scalar-only known deviation.",
    },
    {
        "id": "poster_fallback_live",
        "skip": "needs fake posts-search transport (Python golden captured)",
    },
    {
        "id": "update_check_now_live",
        "skip": "would call real GitHub API from both binaries non-deterministically; Python golden captured via app.state fetcher seam",
    },
]


def stage_live(only=None) -> dict:
    """Live diff. ``only`` (set of case ids) re-verifies just those cases:
    groups run when any member matches, and results are merged into the
    existing report so unrelated cases keep their prior entries."""
    only = set(only or ())
    report_path = HERE / "phase6-diff-report.json"
    servers = BothServers()
    results = []
    try:
        servers.reset()
        servers.start()
        for case in READ_CASES:
            if only and case["id"] not in only:
                continue
            run_case(servers, case, results)
        for group, cases in MUTATION_GROUPS:
            selected = [c for c in cases if not only or c["id"] in only]
            if not selected:
                continue
            servers.reset()
            servers.start()
            for case in selected:
                run_case(servers, case, results)
    finally:
        servers.stop_all()
    if only:
        previous = json.loads(report_path.read_text())["cases"]
        merged = [next((r for r in results if r["id"] == p["id"]), p) for p in previous]
        seen = {p["id"] for p in previous}
        merged.extend(r for r in results if r["id"] not in seen)
        results = merged
    else:
        for case in SKIPPED_LIVE:
            results.append(
                {"id": case["id"], "verdict": "skipped", "reason": case["skip"]}
            )
    counts = {}
    for r in results:
        counts[r["verdict"]] = counts.get(r["verdict"], 0) + 1
    report = {
        "description": "Live both-servers diff (Python uvicorn :18793 vs Go binary :18794) on identically seeded tmp DBs.",
        "denylist": [
            {
                "field": "health.port",
                "justification": "servers intentionally listen on different audit ports",
            },
            {
                "field": "**.free_bytes / stats.total_bytes",
                "justification": "host disk figures at request time (Phase-0 volatile); stream_cache_max_bytes is pinned via env on both sides instead",
            },
            {
                "field": "<ROOT> path prefix",
                "justification": "per-server tmp roots differ by construction; replaced before compare",
            },
            {
                "field": "created_at/updated_at (ts-flagged cases only)",
                "justification": "wall-clock creation timestamps on newly created rows",
            },
        ],
        "counts": counts,
        "cases": results,
    }
    if only:
        report["reverification"] = {
            "note": (
                "Cases re-run after HEAD ea24061 (import/scan panic fix + "
                "stats derived-dest fallback) with the same harness; only "
                "the listed case entries were replaced in this report."
            ),
            "rerun_cases": sorted(only),
        }
    report_path.write_text(json.dumps(report, indent=2) + "\n")
    print("counts:", counts)
    return report


def _sha(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _tree_files(root: Path):
    return sorted(str(p.relative_to(root)) for p in root.rglob("*") if p.is_file())


def _proc_cpu_ticks(pid: int) -> int:
    stat = Path(f"/proc/{pid}/stat").read_text()
    fields = stat.rsplit(")", 1)[1].split()
    utime, stime = int(fields[11]), int(fields[12])
    return utime + stime


def _children(pid: int):
    out = []
    for p in Path("/proc").glob("[0-9]*/stat"):
        try:
            fields = p.read_text().rsplit(")", 1)[1].split()
            ppid = int(fields[1])
            if ppid == pid:
                comm = p.read_text().split("(", 1)[1].rsplit(")", 1)[0]
                out.append((p.parent.name, comm))
        except Exception:
            continue
    return out


def stage_migration() -> dict:
    legacy_src = HERE / "legacy-db" / "circleflix-legacy.db"
    orig_sha = _sha(legacy_src)
    results = {}

    # (a) legacy DB + config pair -> Go boot
    root_a = AUDIT_ROOT / "mig-legacy"
    if root_a.exists():
        import shutil as _sh

        _sh.rmtree(root_a)
    for sub in ("config", "state", "home"):
        (root_a / sub).mkdir(parents=True, exist_ok=True)
    (root_a / "config" / "settings.json").write_text(
        (HERE / "legacy-db" / "settings-legacy.json").read_text()
    )
    (root_a / "config" / ".env").write_text(
        (HERE / "legacy-db" / "dotEnv-legacy.txt").read_text()
    )
    db_copy = root_a / "state" / "circleflix.db"
    import shutil as _sh

    _sh.copyfile(legacy_src, db_copy)
    env = serve_env(root_a, GO_PORT)
    env.pop("CIRCLEFLIX_LIBRARY", None)
    env.pop("CIRCLEFLIX_PLAYER", None)
    # tmdb env would mask conversion; drop it so .env value must convert.
    env.pop("CIRCLEFLIX_TMDB_API_KEY", None)
    env["CIRCLEFLIX_DB_PATH"] = str(db_copy)
    log = open(root_a / "go-mig.log", "ab")
    proc = subprocess.Popen(
        [str(GO_BIN), "--console", "-port", str(GO_PORT)],
        env=env,
        cwd=str(root_a),
        stdout=log,
        stderr=log,
        start_new_session=True,
    )
    try:
        wait_health(GO_PORT, proc, "go-migration")
        results["legacy_titles"] = request(GO_PORT, "GET", "/api/titles")
        results["legacy_episode1"] = request(GO_PORT, "GET", "/api/episodes/1")
        results["legacy_settings"] = request(GO_PORT, "GET", "/api/settings")
        cfg_json = root_a / "config" / "config.json"
        results["config_json_exists"] = cfg_json.is_file()
        if cfg_json.is_file():
            data = json.loads(cfg_json.read_text())
            results["config_json_library"] = (
                data.get("library_path")
                or data.get("libraryPath")
                or data.get("CIRCLEFLIX_LIBRARY")
            )
            results["config_json_keys"] = sorted(data.keys())
        results["state_files"] = _tree_files(root_a / "state")
        results["config_files"] = _tree_files(root_a / "config")
        import sqlite3

        conn = sqlite3.connect(str(db_copy))
        try:
            results["user_version"] = conn.execute("PRAGMA user_version").fetchone()[0]
            results["integrity"] = conn.execute("PRAGMA integrity_check").fetchone()[0]
            results["counts"] = {
                t: conn.execute(f"SELECT count(*) FROM {t}").fetchone()[0]
                for t in ("titles", "episodes", "download_jobs")
            }
        finally:
            conn.close()
    finally:
        stop(proc)
    results["legacy_original_sha_unchanged"] = _sha(legacy_src) == orig_sha

    # (c) downgrade: Python boots on the Go-migrated copy
    root_c = AUDIT_ROOT / "downgrade-py"
    if root_c.exists():
        _sh.rmtree(root_c)
    for sub in ("config", "state", "home", "library"):
        (root_c / sub).mkdir(parents=True, exist_ok=True)
    _sh.copyfile(db_copy, root_c / "db.sqlite")
    proc2 = start_py(root_c)
    try:
        wait_health(PY_PORT, proc2, "python-downgrade")
        results["downgrade_titles"] = request(PY_PORT, "GET", "/api/titles")
    finally:
        stop(proc2)

    # (b) fresh empty dirs -> Go first boot
    root_b = AUDIT_ROOT / "mig-fresh"
    if root_b.exists():
        _sh.rmtree(root_b)
    for sub in ("config", "state", "home", "library"):
        (root_b / sub).mkdir(parents=True, exist_ok=True)
    proc3 = start_go(root_b)
    try:
        wait_health(GO_PORT, proc3, "go-fresh")
        results["fresh_titles"] = request(GO_PORT, "GET", "/api/titles")
        results["fresh_files"] = _tree_files(root_b)
        import sqlite3

        dbp = root_b / "state" / "circleflix.db"
        if dbp.is_file():
            conn = sqlite3.connect(str(dbp))
            try:
                results["fresh_user_version"] = conn.execute(
                    "PRAGMA user_version"
                ).fetchone()[0]
                results["fresh_tables"] = [
                    r[0]
                    for r in conn.execute(
                        "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name"
                    )
                ]
            finally:
                conn.close()
    finally:
        stop(proc3)

    out = {
        "description": "Go migration dry-runs (legacy fixture, fresh boot, Python-on-Go-stamped downgrade).",
        "legacy_original_sha_before": orig_sha,
        "results": json.loads(
            json.dumps(results, default=str).replace(str(Path.home()), "<HOME>")
        ),
    }
    (HERE / "phase6-migration.json").write_text(
        json.dumps(out, indent=2, default=str) + "\n"
    )
    print(
        json.dumps(
            {
                k: v
                for k, v in results.items()
                if k not in ("legacy_titles", "downgrade_titles")
            },
            indent=1,
            default=str,
        )[:3000]
    )
    return out


def stage_idle() -> dict:
    root = AUDIT_ROOT / "idle"
    if root.exists():
        import shutil as _sh

        _sh.rmtree(root)
    for sub in ("config", "state", "home", "library"):
        (root / sub).mkdir(parents=True, exist_ok=True)
    go = start_go(root)
    py_root = AUDIT_ROOT / "idle-py"
    if py_root.exists():
        import shutil as _sh

        _sh.rmtree(py_root)
    for sub in ("config", "state", "home", "library"):
        (py_root / sub).mkdir(parents=True, exist_ok=True)
    # empty py db via init through boot (uvicorn lifespan init_db)
    py = start_py(py_root)
    try:
        wait_health(GO_PORT, go, "go-idle")
        wait_health(PY_PORT, py, "py-idle")
        time.sleep(2)
        hz = os.sysconf("SC_CLK_TCK")
        g0, p0 = _proc_cpu_ticks(go.pid), _proc_cpu_ticks(py.pid)
        time.sleep(30)
        g1, p1 = _proc_cpu_ticks(go.pid), _proc_cpu_ticks(py.pid)
        go_children = _children(go.pid)
        py_children = _children(py.pid)

        def conns(pid):
            try:
                out = subprocess.run(
                    ["ss", "-tnp"], capture_output=True, text=True, timeout=10
                ).stdout
                return [l for l in out.splitlines() if f"pid={pid}," in l]
            except Exception as e:
                return [f"ss failed: {e}"]

        result = {
            "go": {
                "cpu_ticks_30s": g1 - g0,
                "cpu_seconds_30s": (g1 - g0) / hz,
                "children": go_children,
                "connections": conns(go.pid),
            },
            "py": {
                "cpu_ticks_28s_window": p1 - p0,
                "cpu_seconds": (p1 - p0) / hz,
                "children": py_children,
                "connections": conns(py.pid),
            },
            "clk_tck": hz,
            "note": "Go sampled over 30s window after 2s settle; Python same window (started together). Tick=1/100s typical.",
        }
    finally:
        stop(go)
        stop(py)
    (HERE / "phase6-idle.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps(result, indent=1))
    return result


def main():
    stage = sys.argv[1] if len(sys.argv) > 1 else "all"
    only = sys.argv[2:]
    if stage in ("live", "all"):
        stage_live(only or None)
    if stage in ("migration", "all"):
        stage_migration()
    if stage in ("idle", "all"):
        stage_idle()


if __name__ == "__main__":
    main()
